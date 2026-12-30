package vmmdriver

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
	"github.com/Nwflower/reims-go/internal/linux/driverutil"
)

func (d *Driver) ValidateCreate(_ context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	name := strings.TrimSpace(req.Name)
	if name == "" {
		issues = append(issues, driver.ValidationIssue{
			Field:   "name",
			Code:    "required",
			Message: "Linux VM name is required",
		})
	} else if !reVMName.MatchString(name) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "name",
			Code:    "invalid_format",
			Message: fmt.Sprintf("invalid VM name %q (use letters, digits, '.', '_', '-')", name),
		})
	}

	kernel := driverutil.StringOpt(req.Options, "kernel")
	fwCode := driverutil.StringOpt(req.Options, "firmware_code")
	if kernel == "" && fwCode == "" {
		issues = append(issues, driver.ValidationIssue{
			Field:   "kernel",
			Code:    "required",
			Message: "either kernel or firmware_code path is required for reims-vmm boot",
		})
	} else {
		if kernel != "" && !isRegularFile(kernel) {
			issues = append(issues, driver.ValidationIssue{
				Field:   "kernel",
				Code:    "not_found",
				Message: fmt.Sprintf("kernel file %q does not exist or is a directory", kernel),
			})
		}
		if fwCode != "" && !isRegularFile(fwCode) {
			issues = append(issues, driver.ValidationIssue{
				Field:   "firmware_code",
				Code:    "not_found",
				Message: fmt.Sprintf("firmware_code file %q does not exist or is a directory", fwCode),
			})
		}
	}

	for _, optField := range []string{"initrd", "firmware_vars", "disk", "disk_path", "cloud_init_user_data", "cloud_init_meta_data"} {
		if p := driverutil.StringOpt(req.Options, optField); p != "" && !isRegularFile(p) {
			issues = append(issues, driver.ValidationIssue{
				Field:   optField,
				Code:    "not_found",
				Message: fmt.Sprintf("%s file %q does not exist or is a directory", optField, p),
			})
		}
	}

	if cpus, ok, err := driverutil.IntOpt(req.Options, "cpus"); err != nil || (ok && (cpus < minCPUs || cpus > maxCPUs)) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "cpus",
			Code:    "out_of_range",
			Message: fmt.Sprintf("cpus must be an integer between %d and %d", minCPUs, maxCPUs),
		})
	}
	if mem, ok, err := driverutil.IntOpt(req.Options, "memory_mib"); err != nil || (ok && (mem < minMemoryMiB || mem > maxMemoryMiB)) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "memory_mib",
			Code:    "out_of_range",
			Message: fmt.Sprintf("memory_mib must be an integer between %d and %d", minMemoryMiB, maxMemoryMiB),
		})
	}
	if port, ok, err := driverutil.IntOpt(req.Options, "ssh_port"); err != nil || (ok && (port < 1 || port > 65535)) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "ssh_port",
			Code:    "out_of_range",
			Message: "ssh_port must be an integer between 1 and 65535",
		})
	}
	return issues
}

func (d *Driver) Create(ctx context.Context, req driver.CreateRequest, _, _ io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if issues := d.ValidateCreate(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	name := strings.TrimSpace(req.Name)
	unlock := d.vmLocks.Lock(name)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, _, err := d.findOwnedVM(name); err == nil {
		return fmt.Errorf("reims-vmm VM %q already exists", name)
	}

	vmDir, err := CreateVMDirectory(d.dataRoot(), VMRoot, name, req.Dir)
	if err != nil {
		return err
	}
	created := createdPaths{vmDir}

	// Write owner marker BEFORE creating any disk or config file (D3/D7).
	if err := driver.WriteOwnerDriver(vmDir, d.ID()); err != nil {
		created.rollback()
		return fmt.Errorf("write owner marker: %w", err)
	}
	created.add(filepath.Join(vmDir, driver.OwnerMarkerFile))

	cfg, err := d.buildConfigFromCreate(ctx, name, vmDir, req.Options, &created)
	if err != nil {
		created.rollback()
		return err
	}
	if err := driver.WriteVMRecord(vmDir, configFilename, cfg); err != nil {
		created.rollback()
		return fmt.Errorf("write %s: %w", configFilename, err)
	}
	return nil
}

func (d *Driver) buildConfigFromCreate(ctx context.Context, name, vmDir string, opts map[string]any, created *createdPaths) (VMConfig, error) {
	cpus := defaultCPUs
	if v, ok, _ := driverutil.IntOpt(opts, "cpus"); ok {
		cpus = v
	}
	memMiB := defaultMemoryMiB
	if v, ok, _ := driverutil.IntOpt(opts, "memory_mib"); ok {
		memMiB = v
	}
	netEnabled := true
	if v, ok, err := driverutil.BoolOpt(opts, "net_enabled"); err == nil && ok {
		netEnabled = v
	}
	sshPort := defaultSSHPort
	if v, ok, _ := driverutil.IntOpt(opts, "ssh_port"); ok {
		sshPort = v
	}

	var disks []DiskConfig
	diskPath := driverutil.StringOpt(opts, "disk")
	if diskPath == "" {
		diskPath = driverutil.StringOpt(opts, "disk_path")
	}
	if diskPath != "" {
		readonly := false
		if v, ok, err := driverutil.BoolOpt(opts, "disk_readonly"); err == nil && ok {
			readonly = v
		}
		convertQCOW2, hasConvertOpt, _ := driverutil.BoolOpt(opts, "convert_qcow2")
		if !hasConvertOpt {
			if isQCOW2, err := distro.IsQCOW2File(diskPath); err == nil && isQCOW2 {
				convertQCOW2 = true
			}
		}
		if convertQCOW2 {
			rawDst := filepath.Join(vmDir, "disk.raw")
			if _, err := distro.ConvertQCOW2ToRaw(ctx, diskPath, rawDst, nil); err != nil {
				return VMConfig{}, fmt.Errorf("convert qcow2 disk: %w", err)
			}
			created.add(rawDst)
			diskPath = rawDst
		}
		disks = append(disks, DiskConfig{Path: diskPath, ReadOnly: readonly})
	}

	distroSlug := driverutil.StringOpt(opts, "distro")
	if distroSlug == "" {
		distroSlug = "linux"
	}

	sshUser := driverutil.StringOpt(opts, "ssh_user")
	var cloudInit *CloudInitConfig
	ud := driverutil.StringOpt(opts, "cloud_init_user_data")
	md := driverutil.StringOpt(opts, "cloud_init_meta_data")
	if ud != "" || md != "" {
		cloudInit = &CloudInitConfig{UserData: ud, MetaData: md}
	} else {
		autoCI := true
		if v, ok, err := driverutil.BoolOpt(opts, "auto_cloud_init"); err == nil && ok {
			autoCI = v
		}
		if autoCI && netEnabled && len(disks) > 0 && !disks[0].ReadOnly {
			generated, resolvedUser, err := created.ensureDefaultCloudInit(
				vmDir,
				name,
				distroSlug,
				sshUser,
				driverutil.StringOpt(opts, "ssh_authorized_key"),
			)
			if err != nil {
				return VMConfig{}, err
			}
			cloudInit = generated
			sshUser = resolvedUser
		}
	}

	var displayCfg *DisplayConfig
	gpuEnabled, hasGPUOpt, _ := driverutil.BoolOpt(opts, "gpu_enabled")
	windowEnabled, _, _ := driverutil.BoolOpt(opts, "window_enabled")
	dispW, _, _ := driverutil.IntOpt(opts, "display_width")
	dispH, _, _ := driverutil.IntOpt(opts, "display_height")
	if windowEnabled {
		gpuEnabled = true
	}
	if !hasGPUOpt && driverutil.StringOpt(opts, "firmware_code") != "" {
		gpuEnabled = true
	}
	if gpuEnabled || dispW > 0 || dispH > 0 {
		if dispW <= 0 {
			dispW = 1280
		}
		if dispH <= 0 {
			dispH = 768
		}
		displayCfg = &DisplayConfig{
			Enabled: true,
			Width:   dispW,
			Height:  dispH,
			Window:  windowEnabled,
		}
	}

	return VMConfig{
		Schema:    ConfigSchemaVersion,
		Name:      name,
		Distro:    distroSlug,
		Version:   driverutil.StringOpt(opts, "version"),
		Arch:      "amd64",
		SSHUser:   sshUser,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		CPUs:      cpus,
		MemoryMiB: memMiB,
		Boot: BootConfig{
			Kernel:       driverutil.StringOpt(opts, "kernel"),
			Initrd:       driverutil.StringOpt(opts, "initrd"),
			Cmdline:      driverutil.StringOpt(opts, "cmdline"),
			FirmwareCode: driverutil.StringOpt(opts, "firmware_code"),
			FirmwareVars: driverutil.StringOpt(opts, "firmware_vars"),
		},
		Disks:     disks,
		CloudInit: cloudInit,
		Net: NetConfig{
			Enabled: netEnabled,
			SSHPort: sshPort,
		},
		Display: displayCfg,
	}, nil
}

func (d *Driver) ValidateSet(_ context.Context, req driver.SetRequest) []driver.ValidationIssue {
	issues := driverutil.ValidateName(req.Name)
	for k := range req.Changes {
		switch k {
		case "cpus":
			if v, ok, err := driverutil.IntOpt(req.Changes, k); err != nil || !ok || v < minCPUs || v > maxCPUs {
				issues = append(issues, driver.ValidationIssue{
					Field:   k,
					Code:    "out_of_range",
					Message: fmt.Sprintf("cpus must be an integer between %d and %d", minCPUs, maxCPUs),
				})
			}
		case "memory_mib":
			if v, ok, err := driverutil.IntOpt(req.Changes, k); err != nil || !ok || v < minMemoryMiB || v > maxMemoryMiB {
				issues = append(issues, driver.ValidationIssue{
					Field:   k,
					Code:    "out_of_range",
					Message: fmt.Sprintf("memory_mib must be an integer between %d and %d", minMemoryMiB, maxMemoryMiB),
				})
			}
		case "ssh_port":
			if v, ok, err := driverutil.IntOpt(req.Changes, k); err != nil || !ok || v < 1 || v > 65535 {
				issues = append(issues, driver.ValidationIssue{
					Field:   k,
					Code:    "out_of_range",
					Message: "ssh_port must be an integer between 1 and 65535",
				})
			}
		case "net_enabled", "gpu_enabled", "window_enabled":
			if _, ok, err := driverutil.BoolOpt(req.Changes, k); err != nil || !ok {
				issues = append(issues, driver.ValidationIssue{
					Field:   k,
					Code:    "invalid_type",
					Message: k + " must be a boolean",
				})
			}
		case "cmdline", "distro", "ssh_user", "cloud_init_user_data", "cloud_init_meta_data":
			// Valid string updates.
		default:
			issues = append(issues, driver.ValidationIssue{
				Field:   k,
				Code:    "unknown_field",
				Message: fmt.Sprintf("unsupported reims-vmm setting %q", k),
			})
		}
	}
	return issues
}

func (d *Driver) Set(ctx context.Context, req driver.SetRequest, _, _ io.Writer) error {
	return driverutil.UpdateVM(req, d.ValidateSet(ctx, req), d.findOwnedVM, configFilename, func(cfg *VMConfig) {
		driverutil.ApplyResources(req.Changes, &cfg.CPUs, &cfg.MemoryMiB)
		if v, ok, _ := driverutil.BoolOpt(req.Changes, "net_enabled"); ok {
			cfg.Net.Enabled = v
		}
		if v, ok, _ := driverutil.BoolOpt(req.Changes, "gpu_enabled"); ok {
			if cfg.Display == nil {
				cfg.Display = &DisplayConfig{Width: 1280, Height: 768}
			}
			cfg.Display.Enabled = v
		}
		if v, ok, _ := driverutil.BoolOpt(req.Changes, "window_enabled"); ok {
			if cfg.Display == nil {
				cfg.Display = &DisplayConfig{Enabled: v, Width: 1280, Height: 768}
			}
			cfg.Display.Window = v
			if v {
				cfg.Display.Enabled = true
			}
		}
		if v, ok, _ := driverutil.IntOpt(req.Changes, "ssh_port"); ok {
			cfg.Net.SSHPort = v
		}
		if _, ok := req.Changes["cmdline"]; ok {
			cfg.Boot.Cmdline = driverutil.StringOpt(req.Changes, "cmdline")
		}
		if _, ok := req.Changes["distro"]; ok {
			cfg.Distro = driverutil.StringOpt(req.Changes, "distro")
		}
		if _, ok := req.Changes["ssh_user"]; ok {
			cfg.SSHUser = driverutil.StringOpt(req.Changes, "ssh_user")
		}
		if _, ok := req.Changes["cloud_init_user_data"]; ok {
			if cfg.CloudInit == nil {
				cfg.CloudInit = &CloudInitConfig{}
			}
			cfg.CloudInit.UserData = driverutil.StringOpt(req.Changes, "cloud_init_user_data")
		}
		if _, ok := req.Changes["cloud_init_meta_data"]; ok {
			if cfg.CloudInit == nil {
				cfg.CloudInit = &CloudInitConfig{}
			}
			cfg.CloudInit.MetaData = driverutil.StringOpt(req.Changes, "cloud_init_meta_data")
		}
	})
}

func isRegularFile(path string) bool {
	info, err := os.Stat(strings.TrimSpace(path))
	return err == nil && !info.IsDir()
}
