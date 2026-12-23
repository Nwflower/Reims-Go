package androiddriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/distro"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
)

func (d *Driver) ValidateCreate(_ context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	name := strings.TrimSpace(req.Name)
	if name == "" {
		issues = append(issues, driver.ValidationIssue{Field: "name", Code: "required", Message: "Android VM name is required"})
	} else if !reVMName.MatchString(name) {
		issues = append(issues, driver.ValidationIssue{Field: "name", Code: "invalid_format", Message: fmt.Sprintf("invalid VM name %q", name)})
	}

	mediaPath := firstNonEmpty(strOpt(req.Options, "media_path"), strOpt(req.Options, "disk"))
	if mediaPath == "" {
		issues = append(issues, driver.ValidationIssue{Field: "media_path", Code: "required", Message: "Android ISO or image path is required"})
	} else if !isFile(mediaPath) {
		issues = append(issues, driver.ValidationIssue{Field: "media_path", Code: "not_found", Message: fmt.Sprintf("media file %q does not exist", mediaPath)})
	} else {
		var inspector distro.AndroidMediaInspector
		inspected, err := inspector.Inspect(mediaPath)
		if err != nil {
			issues = append(issues, driver.ValidationIssue{
				Field:   "media_path",
				Code:    "invalid_media",
				Message: fmt.Sprintf("failed to inspect Android media %q: %v", mediaPath, err),
			})
		} else if inspected.RecommendedRoute == distro.AndroidRouteOEMPackage ||
			inspected.Format == distro.AndroidMediaPayloadBin ||
			inspected.Format == distro.AndroidMediaOTAZip ||
			inspected.Format == distro.AndroidMediaEncryptedOEM ||
			inspected.Format == distro.AndroidMediaFastbootTGZ {
			issues = append(issues, driver.ValidationIssue{
				Field:   "media_path",
				Code:    "unsupported_arch",
				Message: "ARM64/OEM ROM packages cannot boot natively on Windows x64 WHP yet; use an official x86_64 Android ISO (e.g. Bliss OS x86_64)",
			})
		} else if !inspected.Supported || inspected.Format != distro.AndroidMediaISO || inspected.RecommendedRoute != distro.AndroidRouteX86ISO {
			issues = append(issues, driver.ValidationIssue{
				Field:   "media_path",
				Code:    "unsupported_media",
				Message: fmt.Sprintf("media %q (%s) cannot boot directly via UEFI ISO; supply a valid x86_64 Android ISO", mediaPath, inspected.Format),
			})
		}
	}

	fwCode, _ := d.resolveFirmware(req.Options)
	if fwCode == "" {
		issues = append(issues, driver.ValidationIssue{Field: "firmware_code", Code: "required", Message: "UEFI OVMF_CODE_4M.fd firmware is required"})
	} else if !isFile(fwCode) {
		issues = append(issues, driver.ValidationIssue{Field: "firmware_code", Code: "not_found", Message: fmt.Sprintf("firmware_code %q does not exist", fwCode)})
	}

	if cpus, ok, err := intOpt(req.Options, "cpus"); err != nil || (ok && (cpus < minCPUs || cpus > maxCPUs)) {
		issues = append(issues, driver.ValidationIssue{Field: "cpus", Code: "out_of_range", Message: fmt.Sprintf("cpus must be between %d and %d", minCPUs, maxCPUs)})
	}
	if mem, ok, err := intOpt(req.Options, "memory_mib"); err != nil || (ok && (mem < minMemoryMiB || mem > maxMemoryMiB)) {
		issues = append(issues, driver.ValidationIssue{Field: "memory_mib", Code: "out_of_range", Message: fmt.Sprintf("memory_mib must be between %d and %d", minMemoryMiB, maxMemoryMiB)})
	}
	if gb, ok, err := intOpt(req.Options, "data_disk_gb"); err != nil || (ok && (gb < 0 || gb > maxDataDiskGB)) {
		issues = append(issues, driver.ValidationIssue{Field: "data_disk_gb", Code: "out_of_range", Message: fmt.Sprintf("data_disk_gb must be between 0 and %d", maxDataDiskGB)})
	}
	return issues
}

func (d *Driver) Create(ctx context.Context, req driver.CreateRequest, _, _ io.Writer) error {
	if issues := d.ValidateCreate(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	name := strings.TrimSpace(req.Name)
	unlock := d.lockVM(name)
	defer unlock()

	if _, _, err := d.findOwnedVM(name); err == nil {
		return fmt.Errorf("Android VM %q already exists", name)
	}
	vmsRoot := d.vmsRoot()
	if vmsRoot == "" {
		return errors.New("data root is not configured")
	}
	vmDir := strings.TrimSpace(req.Dir)
	if vmDir == "" {
		vmDir = filepath.Join(vmsRoot, name)
	} else {
		vmDir = filepath.Clean(vmDir)
		if !isPathWithinRoot(vmDir, vmsRoot) {
			return fmt.Errorf("Android VM directory %q must reside inside %q", vmDir, vmsRoot)
		}
	}
	if err := os.MkdirAll(filepath.Dir(vmDir), 0o755); err != nil {
		return err
	}
	// Require a brand-new directory so Create never overwrites or removes an existing user folder.
	if err := os.Mkdir(vmDir, 0o755); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("Android VM directory %q already exists", vmDir)
		}
		return err
	}
	var createdFiles []string
	cleanup := func() {
		for i := len(createdFiles) - 1; i >= 0; i-- {
			_ = os.Remove(createdFiles[i])
		}
		_ = os.Remove(vmDir)
	}

	if err := driver.WriteOwnerDriver(vmDir, d.ID()); err != nil {
		cleanup()
		return err
	}
	createdFiles = append(createdFiles, filepath.Join(vmDir, driver.OwnerMarkerFile))

	cpus := defaultCPUs
	if v, ok, _ := intOpt(req.Options, "cpus"); ok {
		cpus = v
	}
	memMiB := defaultMemoryMiB
	if v, ok, _ := intOpt(req.Options, "memory_mib"); ok {
		memMiB = v
	}
	dataGB := defaultDataDiskGB
	if v, ok, _ := intOpt(req.Options, "data_disk_gb"); ok {
		dataGB = v
	}
	windowEnabled := true
	if v, ok, err := boolOpt(req.Options, "window_enabled"); err == nil && ok {
		windowEnabled = v
	}
	fwCode, fwVarsSrc := d.resolveFirmware(req.Options)
	fwVars := ""
	if fwVarsSrc != "" {
		if !isFile(fwVarsSrc) {
			cleanup()
			return fmt.Errorf("firmware_vars template %q does not exist", fwVarsSrc)
		}
		dstVars := filepath.Join(vmDir, nvramVarsFilename)
		raw, err := os.ReadFile(fwVarsSrc)
		if err != nil {
			cleanup()
			return fmt.Errorf("read firmware_vars template %q: %w", fwVarsSrc, err)
		}
		if err := os.WriteFile(dstVars, raw, 0o644); err != nil {
			cleanup()
			return fmt.Errorf("write VM firmware_vars %q: %w", dstVars, err)
		}
		fwVars = dstVars
		createdFiles = append(createdFiles, dstVars)
	}

	dataDiskPath := ""
	if dataGB > 0 {
		dataDiskPath = filepath.Join(vmDir, dataDiskFilename)
		if err := distro.CreateSparseRawDisk(dataDiskPath, int64(dataGB)*1024*1024*1024); err != nil {
			cleanup()
			return fmt.Errorf("create persistent data disk: %w", err)
		}
		createdFiles = append(createdFiles, dataDiskPath)
	}

	mediaPath := firstNonEmpty(strOpt(req.Options, "media_path"), strOpt(req.Options, "disk"))
	distroName := strOpt(req.Options, "distro")
	if distroName == "" {
		distroName = "blissos"
	}
	cfg := androidConfig{
		Schema:       1,
		Name:         name,
		Distro:       distroName,
		Version:      strOpt(req.Options, "version"),
		Arch:         "amd64",
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		CPUs:         cpus,
		MemoryMiB:    memMiB,
		MediaPath:    mediaPath,
		DataDiskPath: dataDiskPath,
		DataDiskGB:   dataGB,
		FirmwareCode: fwCode,
		FirmwareVars: fwVars,
		ADBPort:      defaultADBPort,
		Display: &vmmdriver.DisplayConfig{
			Enabled: true,
			Width:   defaultDisplayW,
			Height:  defaultDisplayH,
			Window:  windowEnabled,
		},
	}
	if err := driver.WriteVMRecord(vmDir, configFilename, cfg); err != nil {
		cleanup()
		return err
	}
	return nil
}

func (d *Driver) ValidateSet(_ context.Context, req driver.SetRequest) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	if strings.TrimSpace(req.Name) == "" {
		issues = append(issues, driver.ValidationIssue{Field: "name", Code: "required", Message: "VM name is required"})
	}
	for k := range req.Changes {
		switch k {
		case "cpus":
			if v, ok, err := intOpt(req.Changes, k); err != nil || !ok || v < minCPUs || v > maxCPUs {
				issues = append(issues, driver.ValidationIssue{Field: k, Code: "out_of_range", Message: "cpus out of range"})
			}
		case "memory_mib":
			if v, ok, err := intOpt(req.Changes, k); err != nil || !ok || v < minMemoryMiB || v > maxMemoryMiB {
				issues = append(issues, driver.ValidationIssue{Field: k, Code: "out_of_range", Message: "memory_mib out of range"})
			}
		case "window_enabled":
			if _, ok, err := boolOpt(req.Changes, k); err != nil || !ok {
				issues = append(issues, driver.ValidationIssue{Field: k, Code: "invalid_type", Message: "window_enabled must be boolean"})
			}
		default:
			issues = append(issues, driver.ValidationIssue{Field: k, Code: "unknown_field", Message: fmt.Sprintf("unsupported Android setting %q", k)})
		}
	}
	return issues
}

func (d *Driver) Set(ctx context.Context, req driver.SetRequest, _, _ io.Writer) error {
	if issues := d.ValidateSet(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	cfg, vmDir, err := d.findOwnedVM(req.Name)
	if err != nil {
		return err
	}
	if v, ok, _ := intOpt(req.Changes, "cpus"); ok {
		cfg.CPUs = v
	}
	if v, ok, _ := intOpt(req.Changes, "memory_mib"); ok {
		cfg.MemoryMiB = v
	}
	if v, ok, _ := boolOpt(req.Changes, "window_enabled"); ok {
		if cfg.Display == nil {
			cfg.Display = &vmmdriver.DisplayConfig{Enabled: true, Width: defaultDisplayW, Height: defaultDisplayH}
		}
		cfg.Display.Window = v
	}
	return driver.WriteVMRecord(vmDir, configFilename, cfg)
}
