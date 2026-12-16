package goldengate

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

var (
	reVMName   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	reRes      = regexp.MustCompile(`^\d{3,4}x\d{3,4}$`)
	reMACAddr  = regexp.MustCompile(`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)
	reScriptOK = regexp.MustCompile(`isa-applesmc,osk=([^\s"'\x60]+)`)
)

type ggProfile struct {
	Adopted         bool   `json:"adopted,omitempty"`
	ImportMode      string `json:"import_mode,omitempty"`
	OverlayMode     bool   `json:"overlay_mode,omitempty"`
	SourceDir       string `json:"source_dir,omitempty"`
	StorageDir      string `json:"storage_dir,omitempty"`
	StorageOwned    bool   `json:"storage_owned,omitempty"`
	BaseDisk        string `json:"base_disk,omitempty"`
	ActiveDisk      string `json:"active_disk"`
	OpenCore        string `json:"opencore"`
	FirmwareCode    string `json:"firmware_code"`
	FirmwareVars    string `json:"firmware_vars"`
	ToolsISO        string `json:"tools_iso,omitempty"`
	GuestToolsDisk  *bool  `json:"guest_tools_disk,omitempty"`
	CPUs            int    `json:"cpus"`
	MemoryMiB       int    `json:"memory_mib"`
	Resolution      string `json:"resolution"`
	CPUModel        string `json:"cpu_model"`
	MAC             string `json:"mac"`
	Audio           string `json:"audio,omitempty"`
	GPU             string `json:"gpu,omitempty"`
	AMDUnifiedLayer bool   `json:"amd_unified_layer"`
	SMCOSK          string `json:"smc_osk,omitempty"`
	LastSSHPort     int    `json:"last_ssh_port,omitempty"`
}

type externalManagerConfig struct {
	Schema       int    `json:"schema"`
	CPUs         int    `json:"cpus"`
	MemoryMiB    int    `json:"memory_mib"`
	Resolution   string `json:"resolution"`
	CPU          string `json:"cpu"`
	MAC          string `json:"mac"`
	BaseDisk     string `json:"base_disk"`
	ActiveDisk   string `json:"active_disk"`
	OpenCore     string `json:"opencore"`
	FirmwareCode string `json:"firmware_code"`
	FirmwareVars string `json:"firmware_vars"`
	Audio        string `json:"audio"`
}

func randomAppleMAC() (string, error) {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("3c:22:fb:%02x:%02x:%02x", b[0], b[1], b[2]), nil
}

func readAdoptedConfig(sourceDir string) (ggProfile, error) {
	sourceDir = filepath.Clean(strings.TrimSpace(sourceDir))
	if sourceDir == "" {
		return ggProfile{}, errors.New("select an existing Golden Gate VM folder or .qcow2 disk")
	}
	cfgPath := filepath.Join(sourceDir, "state", "config.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if ggProf, ggErr := readAdoptedReimsGoProfile(sourceDir); ggErr == nil {
			return ggProf, nil
		}
		if sibProf, sibErr := readAdoptedSiblingFiles(sourceDir, ""); sibErr == nil {
			return sibProf, nil
		}
		return ggProfile{}, fmt.Errorf("read %s: %w", cfgPath, err)
	}
	var ext externalManagerConfig
	if err := json.Unmarshal(raw, &ext); err != nil {
		return ggProfile{}, fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	if ext.Schema != 1 {
		return ggProfile{}, fmt.Errorf("unsupported ReimsManager config schema %d", ext.Schema)
	}
	profile := normalizeAdoptedProfile(ggProfile{
		Adopted:         true,
		SourceDir:       sourceDir,
		BaseDisk:        ext.BaseDisk,
		ActiveDisk:      ext.ActiveDisk,
		OpenCore:        ext.OpenCore,
		FirmwareCode:    ext.FirmwareCode,
		FirmwareVars:    ext.FirmwareVars,
		CPUs:            ext.CPUs,
		MemoryMiB:       ext.MemoryMiB,
		Resolution:      strings.TrimSpace(ext.Resolution),
		CPUModel:        strings.TrimSpace(ext.CPU),
		MAC:             strings.TrimSpace(ext.MAC),
		Audio:           strings.TrimSpace(ext.Audio),
		GPU:             "auto",
		AMDUnifiedLayer: true,
	}, sourceDir)
	return profile, validateProfileMedia(profile)
}

func normalizeAdoptedProfile(profile ggProfile, sourceDir string) ggProfile {
	if profile.CPUs < 1 {
		profile.CPUs = 8
	}
	if profile.MemoryMiB < 8192 {
		profile.MemoryMiB = 8192
	}
	if !reRes.MatchString(profile.Resolution) {
		profile.Resolution = "1920x1080"
	}
	if profile.CPUModel == "" {
		profile.CPUModel = staticCPUModel
	}
	if !reMACAddr.MatchString(profile.MAC) {
		if mac, err := randomAppleMAC(); err == nil {
			profile.MAC = mac
		}
	}
	if profile.Audio == "" {
		profile.Audio = "dsound"
	}
	if profile.GPU == "" {
		profile.GPU = "auto"
	}
	profile.AMDUnifiedLayer = true
	if profile.ToolsISO == "" {
		toolsCand := filepath.Join(sourceDir, "tools", "ReimsTools.iso")
		if info, err := os.Stat(toolsCand); err == nil && info.Mode().IsRegular() {
			profile.ToolsISO = toolsCand
		}
	}
	if profile.SMCOSK == "" {
		profile.SMCOSK = readOSKFromLaunchScript(filepath.Join(sourceDir, "Start macOS 27.ps1"))
	}
	return profile
}

func readAdoptedReimsGoProfile(sourceDir string) (ggProfile, error) {
	raw, err := os.ReadFile(filepath.Join(sourceDir, profileFile))
	if err != nil {
		return ggProfile{}, err
	}
	var p ggProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return ggProfile{}, err
	}
	p.Adopted = true
	p.SourceDir = sourceDir
	p = normalizeAdoptedProfile(p, sourceDir)
	return p, validateProfileMedia(p)
}

func firstRegularFile(cands ...string) string {
	for _, c := range cands {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return c
		}
	}
	return ""
}

func readAdoptedSiblingFiles(root, diskPath string) (ggProfile, error) {
	oc := firstRegularFile(
		filepath.Join(root, "OpenCore.img"),
		filepath.Join(root, "opencore", "OpenCore.img"),
		filepath.Join(root, "firmware", "OpenCore.img"),
		filepath.Join(root, "firmware", "opencore-1.0.8", "OpenCore.img"),
	)
	fwVars := firstRegularFile(
		filepath.Join(root, "OVMF_VARS.fd"),
		filepath.Join(root, "firmware", "OVMF_VARS.fd"),
		filepath.Join(root, "edk2-i386-vars.fd"),
		filepath.Join(root, "firmware", "edk2-i386-vars.fd"),
	)
	fwCode := firstRegularFile(
		filepath.Join(root, "OVMF_CODE.fd"),
		filepath.Join(root, "firmware", "OVMF_CODE.fd"),
		filepath.Join(root, "edk2-x86_64-code.fd"),
		filepath.Join(root, "firmware", "edk2-x86_64-code.fd"),
	)
	if diskPath == "" {
		diskPath = firstRegularFile(
			filepath.Join(root, "current.qcow2"),
			filepath.Join(root, "disks", "current.qcow2"),
			filepath.Join(root, "base.qcow2"),
			filepath.Join(root, "disks", "base.qcow2"),
		)
	}
	if oc == "" || fwVars == "" || fwCode == "" || diskPath == "" {
		return ggProfile{}, errors.New("missing Golden Gate VM files")
	}
	p := normalizeAdoptedProfile(ggProfile{
		Adopted:      true,
		SourceDir:    root,
		ActiveDisk:   diskPath,
		OpenCore:     oc,
		FirmwareCode: fwCode,
		FirmwareVars: fwVars,
	}, root)
	return p, validateProfileMedia(p)
}

func readAdoptedDisk(diskPath string) (ggProfile, error) {
	diskPath = filepath.Clean(strings.TrimSpace(diskPath))
	info, err := os.Stat(diskPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return ggProfile{}, fmt.Errorf("missing or invalid disk image: %s", diskPath)
	}
	parent := filepath.Dir(diskPath)
	roots := []string{parent}
	if grand := filepath.Dir(parent); grand != parent {
		roots = append(roots, grand)
	}
	for _, root := range roots {
		if _, err := os.Stat(filepath.Join(root, "state", "config.json")); err == nil {
			p, err := readAdoptedConfig(root)
			if err != nil {
				return ggProfile{}, err
			}
			p.ActiveDisk = diskPath
			p.BaseDisk = ""
			return p, validateProfileMedia(p)
		}
		if p, err := readAdoptedReimsGoProfile(root); err == nil {
			p.ActiveDisk = diskPath
			p.BaseDisk = ""
			return p, validateProfileMedia(p)
		}
		if p, err := readAdoptedSiblingFiles(root, diskPath); err == nil {
			return p, nil
		}
	}
	return ggProfile{}, fmt.Errorf("could not find OpenCore.img, OVMF firmware, or VM config next to %s — select a Golden Gate VM folder or pick a .qcow2 inside one", diskPath)
}

func readOSKFromLaunchScript(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if m := reScriptOK.FindSubmatch(raw); len(m) == 2 {
		return string(m[1])
	}
	return ""
}

func validateProfileMedia(p ggProfile) error {
	for _, item := range []struct {
		label, path string
	}{
		{"active disk", p.ActiveDisk},
		{"OpenCore image", p.OpenCore},
		{"OVMF firmware code", p.FirmwareCode},
		{"OVMF NVRAM vars", p.FirmwareVars},
	} {
		if strings.TrimSpace(item.path) == "" {
			return fmt.Errorf("missing %s path", item.label)
		}
		info, err := os.Stat(item.path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("missing or invalid %s: %s", item.label, item.path)
		}
	}
	if strings.TrimSpace(p.ToolsISO) != "" {
		info, err := os.Stat(p.ToolsISO)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("missing or invalid tools ISO: %s", p.ToolsISO)
		}
	}
	return nil
}

type parsedCreatePlan struct {
	mode       string // "ipsw" or "import"
	ipswPath   string
	storageDir string
	diskGiB    int
	profile    ggProfile
}

func parseCreatePlan(options map[string]any) (parsedCreatePlan, error) {
	adoptDir, _ := options["adopt_dir"].(string)
	adoptDir = strings.TrimSpace(adoptDir)
	adoptDisk, _ := options["adopt_disk"].(string)
	adoptDisk = strings.TrimSpace(adoptDisk)
	ipswPath, _ := options["restore_ipsw"].(string)
	ipswPath = strings.TrimSpace(ipswPath)
	rawMode, _ := options["install_mode"].(string)
	mode := strings.ToLower(strings.TrimSpace(rawMode))
	if mode == "" {
		if ipswPath != "" || (adoptDir == "" && adoptDisk == "") {
			mode = "ipsw"
		} else {
			mode = "import"
		}
	}
	if mode != "ipsw" && mode != "import" {
		return parsedCreatePlan{}, fmt.Errorf("invalid install_mode %q (want ipsw or import)", rawMode)
	}

	diskGiB := 100
	var profile ggProfile
	if mode == "import" {
		var err error
		switch {
		case adoptDisk != "":
			profile, err = readAdoptedDisk(adoptDisk)
		case adoptDir != "":
			profile, err = readAdoptedConfig(adoptDir)
		default:
			return parsedCreatePlan{}, errors.New("select an existing Golden Gate VM folder or .qcow2 disk")
		}
		if err != nil {
			return parsedCreatePlan{}, err
		}
		profile.ImportMode = "copy"
		if impMode, ok := options["import_mode"].(string); ok && strings.TrimSpace(impMode) != "" {
			switch strings.ToLower(strings.TrimSpace(impMode)) {
			case "copy", "overlay", "link":
				profile.ImportMode = strings.ToLower(strings.TrimSpace(impMode))
			default:
				return parsedCreatePlan{}, fmt.Errorf("invalid import_mode %q (want copy, overlay, or link)", impMode)
			}
		} else if v, ok := options["overlay_mode"].(bool); ok {
			if v {
				profile.ImportMode = "overlay"
			} else {
				profile.ImportMode = "link"
			}
		}
		profile.OverlayMode = profile.ImportMode == "overlay"
	} else {
		if ipswPath == "" {
			return parsedCreatePlan{}, errors.New("select a macOS 27 IPSW restore image")
		}
		if err := validateIPSWFile(ipswPath); err != nil {
			return parsedCreatePlan{}, err
		}
		if g, ok := asInt(options["disk_gib"]); ok && g > 0 {
			if g < 64 || g > 2048 {
				return parsedCreatePlan{}, errors.New("Golden Gate system disk size must be 64–2048 GiB")
			}
			diskGiB = g
		}
		mac, err := randomAppleMAC()
		if err != nil {
			mac = "52:54:00:27:00:01"
		}
		profile = ggProfile{
			Adopted:         false,
			ImportMode:      "ipsw",
			CPUs:            8,
			MemoryMiB:       16384,
			Resolution:      "1920x1080",
			CPUModel:        staticCPUModel,
			MAC:             mac,
			Audio:           "dsound",
			GPU:             "auto",
			AMDUnifiedLayer: true,
		}
	}

	if memStr, ok := options["memory"].(string); ok && strings.TrimSpace(memStr) != "" {
		gb, okGB := reims.ParseSizeGB(memStr)
		if !okGB || gb < 8 || gb > 256 {
			return parsedCreatePlan{}, errors.New("Golden Gate requires 8–256 GB of VM memory")
		}
		profile.MemoryMiB = int(gb * 1024)
	}
	if cpus, ok := asInt(options["cpus"]); ok && cpus > 0 {
		if cpus < 1 || cpus > 64 {
			return parsedCreatePlan{}, errors.New("Golden Gate supports 1–64 CPU cores")
		}
		profile.CPUs = cpus
	}
	if res, ok := options["resolution"].(string); ok && strings.TrimSpace(res) != "" {
		res = strings.TrimSpace(res)
		if !reRes.MatchString(res) {
			return parsedCreatePlan{}, fmt.Errorf("invalid display resolution %q (expected WIDTHxHEIGHT)", res)
		}
		profile.Resolution = res
	}
	if gpu, ok := options["gpu"].(string); ok && strings.TrimSpace(gpu) != "" {
		if err := validateGPUSelector(gpu); err != nil {
			return parsedCreatePlan{}, err
		}
		profile.GPU = strings.TrimSpace(gpu)
	}
	if unified, ok := options["amd_unified_layer"].(bool); ok {
		profile.AMDUnifiedLayer = unified
	}
	if tools, ok := options["tools_iso"].(string); ok && strings.TrimSpace(tools) != "" {
		profile.ToolsISO = strings.TrimSpace(tools)
	}
	if osk, ok := options["smc_osk"].(string); ok && strings.TrimSpace(osk) != "" {
		profile.SMCOSK = strings.TrimSpace(osk)
	}
	if profile.SMCOSK == "" {
		profile.SMCOSK = strings.TrimSpace(os.Getenv("REIMS_GG_SMC_OSK"))
	}
	if mode == "import" {
		if err := validateProfileMedia(profile); err != nil {
			return parsedCreatePlan{}, err
		}
	}
	rawVMDir, _ := options["vm_dir"].(string)
	storageRoot, err := validateStorageRoot(rawVMDir)
	if err != nil {
		return parsedCreatePlan{}, err
	}
	return parsedCreatePlan{mode: mode, ipswPath: ipswPath, storageDir: storageRoot, diskGiB: diskGiB, profile: profile}, nil
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

// prepareDevOverlay creates a CoW overlay referencing source current.qcow2 plus
// isolated copies of OpenCore.img and OVMF_VARS.fd inside <vmDir>/dev-test/.
func prepareDevOverlay(ctx context.Context, cfg *config.Config, vmDir string, profile *ggProfile) error {
	eng, err := ResolveRuntime(cfg)
	if err != nil {
		return err
	}
	qemuImg := filepath.Join(eng.Dir, "bin", "qemu-img.exe")
	ovDir := filepath.Join(vmDir, "dev-test")
	if err := os.MkdirAll(ovDir, 0o755); err != nil {
		return err
	}
	dstDisk := filepath.Join(ovDir, "dev-test.qcow2")
	cmd := exec.CommandContext(ctx, qemuImg, "create", "-f", "qcow2", "-F", "qcow2", "-b", profile.ActiveDisk, dstDisk)
	host.HideConsole(cmd)
	cmd.Env = rt.BuildChildEnv(cfg, eng)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("create CoW overlay %s: %w (%s)", dstDisk, err, strings.TrimSpace(string(out)))
	}
	dstOC := filepath.Join(ovDir, "OpenCore.img")
	if err := copyRegularFile(profile.OpenCore, dstOC); err != nil {
		return fmt.Errorf("copy OpenCore.img: %w", err)
	}
	dstVars := filepath.Join(ovDir, "OVMF_VARS.fd")
	if err := copyRegularFile(profile.FirmwareVars, dstVars); err != nil {
		return fmt.Errorf("copy OVMF_VARS.fd: %w", err)
	}
	profile.ActiveDisk = dstDisk
	profile.OpenCore = dstOC
	profile.FirmwareVars = dstVars
	return nil
}

// prepareCopiedVM flattens and copies the VM disk, OpenCore, firmware, and optional
// tools ISO into vmDir so reims-go owns a standalone, zero-backing-layer VM.
func prepareCopiedVM(ctx context.Context, cfg *config.Config, vmDir string, profile *ggProfile) error {
	if err := checkExternalRuntimeStopped(profile.SourceDir); err != nil {
		return err
	}
	eng, err := ResolveRuntime(cfg)
	if err != nil {
		return err
	}
	qemuImg := filepath.Join(eng.Dir, "bin", "qemu-img.exe")
	disksDir := filepath.Join(vmDir, "disks")
	fwDir := filepath.Join(vmDir, "firmware")
	toolsDir := filepath.Join(vmDir, "tools")
	for _, d := range []string{disksDir, fwDir, toolsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	srcDisk := profile.ActiveDisk
	srcOC := profile.OpenCore
	srcCode := profile.FirmwareCode
	srcVars := profile.FirmwareVars
	srcISO := strings.TrimSpace(profile.ToolsISO)
	dstDisk := filepath.Join(disksDir, "current.qcow2")
	profile.ActiveDisk = dstDisk
	cmd := exec.CommandContext(ctx, qemuImg, "convert", "-O", "qcow2", srcDisk, dstDisk)
	host.HideConsole(cmd)
	cmd.Env = rt.BuildChildEnv(cfg, eng)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("copy/flatten disk %s: %w (%s)", srcDisk, err, strings.TrimSpace(string(out)))
	}
	dstOC := filepath.Join(fwDir, "OpenCore.img")
	profile.OpenCore = dstOC
	if err := copyRegularFile(srcOC, dstOC); err != nil {
		return fmt.Errorf("copy OpenCore.img: %w", err)
	}
	dstCode := filepath.Join(fwDir, "OVMF_CODE.fd")
	profile.FirmwareCode = dstCode
	if err := copyRegularFile(srcCode, dstCode); err != nil {
		return fmt.Errorf("copy OVMF_CODE.fd: %w", err)
	}
	dstVars := filepath.Join(fwDir, "OVMF_VARS.fd")
	profile.FirmwareVars = dstVars
	if err := copyRegularFile(srcVars, dstVars); err != nil {
		return fmt.Errorf("copy OVMF_VARS.fd: %w", err)
	}
	if srcISO != "" {
		dstISO := filepath.Join(toolsDir, "ReimsTools.iso")
		profile.ToolsISO = dstISO
		if err := copyRegularFile(srcISO, dstISO); err != nil {
			return fmt.Errorf("copy tools ISO: %w", err)
		}
	}
	profile.Adopted = false
	profile.OverlayMode = false
	profile.BaseDisk = ""
	profile.SourceDir = ""
	return nil
}

func readGGProfile(dir string) (ggProfile, error) {
	var p ggProfile
	raw, err := os.ReadFile(filepath.Join(dir, profileFile))
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(raw, &p)
	return p, err
}

func (d *GoldenGateDriver) ValidateCreate(ctx context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	if _, err := d.directory(req.Name); err != nil {
		return []driver.ValidationIssue{{Field: "name", Message: err.Error()}}
	}
	if req.Dir != "" {
		return []driver.ValidationIssue{{Field: "dir", Message: "Golden Gate stores its VM profile inside the data root"}}
	}
	plan, err := parseCreatePlan(req.Options)
	if err != nil {
		field := "adopt_dir"
		if plan.mode == "ipsw" || strings.Contains(err.Error(), "IPSW") {
			field = "restore_ipsw"
		}
		return []driver.ValidationIssue{{Field: field, Message: err.Error()}}
	}
	_ = ctx
	return nil
}

func (d *GoldenGateDriver) Create(ctx context.Context, req driver.CreateRequest, stdout, _ io.Writer) error {
	if issues := d.ValidateCreate(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	plan, err := parseCreatePlan(req.Options)
	if err != nil {
		return err
	}
	profile := plan.profile
	dir, err := d.directory(req.Name)
	if err != nil {
		return err
	}
	_, dirStatErr := os.Stat(dir)
	regExisted := dirStatErr == nil
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var ownsRegDir bool
	var storageDir string
	var isCustomStorage bool
	var ownsStorageDir bool
	createdOK := false
	defer func() {
		if createdOK {
			return
		}
		if ownsRegDir {
			_ = os.RemoveAll(dir)
		}
		if ownsStorageDir && storageDir != "" && (profile.SourceDir == "" || !samePathFold(storageDir, profile.SourceDir)) {
			_ = os.RemoveAll(storageDir)
		} else if isCustomStorage && profile.ImportMode != "link" {
			cleanupCustomStorageDir(profile)
		}
	}()
	release, err := lockGGDir(dir)
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Lstat(filepath.Join(dir, profileFile)); err == nil {
		return fmt.Errorf("Golden Gate VM %q already exists", req.Name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ownsRegDir = !regExisted
	cfg := d.config()
	storageDir, isCustomStorage, ownsStorageDir, err = resolveStorageDir(dir, plan.storageDir, req.Name)
	if err != nil {
		return err
	}
	if err := errIfStorageOverlap(storageDir, profile.SourceDir); err != nil {
		return err
	}
	if isCustomStorage && profile.ImportMode != "link" {
		profile.StorageDir = storageDir
		profile.StorageOwned = ownsStorageDir
	}
	switch profile.ImportMode {
	case "ipsw":
		if err := runIPSWBuild(ctx, cfg, storageDir, &profile, plan.ipswPath, plan.diskGiB, stdout); err != nil {
			return err
		}
	case "overlay":
		if err := prepareDevOverlay(ctx, &cfg, storageDir, &profile); err != nil {
			return err
		}
	case "copy":
		if err := prepareCopiedVM(ctx, &cfg, storageDir, &profile); err != nil {
			return err
		}
	}
	if err := driver.WriteOwnerDriver(dir, d.ID()); err != nil {
		return err
	}
	if err := driver.WriteVMRecord(dir, profileFile, profile); err != nil {
		_ = os.Remove(filepath.Join(dir, driver.OwnerMarkerFile))
		return err
	}
	createdOK = true
	if stdout != nil {
		fmt.Fprintf(stdout, "Created %s\n", req.Name)
	}
	return nil
}

// Delete removes only reims-go's registration directory for adopted VMs;
// source files inside SourceDir (disks, OpenCore.img, OVMF_VARS.fd) are never deleted.
func (d *GoldenGateDriver) Delete(_ context.Context, name string, _ bool, _, _ io.Writer) error {
	var vmDir string
	var storedProfile ggProfile
	err := d.withVM(name, func(dir string, proc ggProcess) error {
		if proc.PID != 0 {
			return errors.New("stop the Golden Gate VM before deleting it")
		}
		vmDir = dir
		if p, pErr := readGGProfile(dir); pErr == nil {
			storedProfile = p
		}
		if err := os.RemoveAll(filepath.Join(dir, "dev-test")); err != nil {
			return err
		}
		for _, f := range []string{profileFile, processFile, driver.OwnerMarkerFile, "qemu.log", "serial.log", "qmp.sock"} {
			if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	cleanupCustomStorageDir(storedProfile)
	if vmDir != "" {
		_ = os.RemoveAll(vmDir)
	}
	return nil
}
