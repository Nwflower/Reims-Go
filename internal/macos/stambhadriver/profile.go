package stambhadriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// Treat persisted bridge identity and restore state as driver-owned, not user options.
func stambhaOptions(options map[string]any) (stambhaProfile, error) {
	raw, err := json.Marshal(options)
	if err != nil {
		return stambhaProfile{}, err
	}
	input := struct {
		stambhaProfile
		Memory string `json:"memory"`
	}{stambhaProfile: stambhaProfile{CPUs: 8, Display: true, HostedGPU: true}, Memory: "16G"}
	if err := json.Unmarshal(raw, &input); err != nil {
		return stambhaProfile{}, err
	}
	input.Restore = nil
	input.InstallState = nil
	input.GuestNet = false
	input.BridgeMAC = ""
	input.BridgeUplink = strings.TrimSpace(input.BridgeUplink)
	input.RestoreIPSW = strings.TrimSpace(input.RestoreIPSW)
	if input.RestoreIPSW != "" {
		if _, explicit := options["development_restore"]; !explicit {
			input.DevelopmentRestore = true
		}
	}
	if input.DevelopmentRestore && input.RestoreIPSW == "" {
		return stambhaProfile{}, errors.New("development restore requires an IPSW installer image")
	}
	size, ok := reims.ParseSizeGB(input.Memory)
	if !ok || size < stambhaMinMemoryGB || size > stambhaMaxMemoryGB || input.CPUs < 1 || input.CPUs > 64 {
		return stambhaProfile{}, errors.New("Stambha requires 8–256 GB of VM memory and 1–64 cores")
	}
	if input.RestoreIPSW != "" && size < stambhaMinIPSWMemoryGB {
		return stambhaProfile{}, errors.New("ARM macOS IPSW installation requires at least 12 GB of VM memory (16 GB or more recommended; Stela reserves about 6.4 GiB)")
	}
	input.MemoryMiB = int(size * 1024)
	switch input.Accel {
	case "":
		input.Accel = "whpx"
	case "tcg", "whpx":
	default:
		return stambhaProfile{}, fmt.Errorf("unsupported Stambha accelerator %q", input.Accel)
	}
	switch input.MediaBus {
	case "":
		input.MediaBus = "usb"
	case "usb", "nvme":
	default:
		return stambhaProfile{}, fmt.Errorf("unsupported Stambha boot image bus %q", input.MediaBus)
	}
	input.BootVolume = strings.TrimSpace(input.BootVolume)
	input.USBImage = strings.TrimSpace(input.USBImage)
	input.Disk = strings.TrimSpace(input.Disk)
	input.GPU = strings.TrimSpace(input.GPU)
	if input.GPU == "" && input.HostedGPU {
		input.GPU = "auto"
	}
	if err := validateStambhaGPU(input.GPU); err != nil {
		return stambhaProfile{}, err
	}
	input.StelaArgs = strings.TrimSpace(input.StelaArgs)
	if err := validateStambhaArgs(input.StelaArgs, input.BootVolume != "", input.USBImage != ""); err != nil {
		return stambhaProfile{}, err
	}
	return input.stambhaProfile, nil
}

func validateStambhaGPU(gpu string) error {
	if gpu == "" || strings.EqualFold(gpu, "auto") || stambhaPCIDeviceID.MatchString(gpu) {
		return nil
	}
	if strings.HasSuffix(strings.ToLower(gpu), ".json") {
		info, err := os.Stat(gpu)
		if err != nil {
			return fmt.Errorf("invalid Stambha Vulkan ICD %q: %w", gpu, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("invalid Stambha Vulkan ICD %q", gpu)
		}
		return nil
	}
	return fmt.Errorf("unsupported Stambha GPU selector %q (expected auto, VID:DID, or Vulkan ICD .json)", gpu)
}

func validateStambhaArgs(args string, hasBootVolume, hasUSBImage bool) error {
	if args == "" {
		return nil
	}
	if strings.ContainsAny(args, "\r\n\x00") {
		return errors.New("Stambha boot arguments must be a single line")
	}
	if !hasBootVolume && hasUSBImage {
		return errors.New("stela_args requires a boot_volume directory")
	}
	return nil
}

func sameStambhaPath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func stambhaValidateMedia(vmDir string, profile *stambhaProfile) error {
	if (profile.BootVolume == "") == (profile.USBImage == "") {
		return errors.New("select one Stambha boot media directory or RAW USB image")
	}
	if profile.Disk == "" {
		return errors.New("select a writable RAW or QCOW2 virtual disk")
	}
	for _, src := range []struct {
		path *string
		dir  bool
	}{
		{&profile.BootVolume, true}, {&profile.USBImage, false}, {&profile.Disk, false},
	} {
		if *src.path == "" {
			continue
		}
		path, err := filepath.Abs(*src.path)
		if err != nil {
			return err
		}
		item, err := os.Stat(path)
		if err != nil {
			return err
		}
		if (src.dir && !item.IsDir()) || (!src.dir && (!item.Mode().IsRegular() || item.Size() == 0)) {
			return fmt.Errorf("invalid Stambha media %q", path)
		}
		if src.dir {
			realPath, err := filepath.EvalSymlinks(path)
			if err != nil && !errors.Is(err, os.ErrPermission) {
				return fmt.Errorf("resolve Stambha boot folder %q: %w", path, err)
			}
			if err == nil {
				path = realPath
			}
		}
		*src.path = path
	}
	if profile.BootVolume != "" {
		path := filepath.Join(profile.BootVolume, "EFI", "stela", "stela.cfg")
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return errors.New("the boot folder must contain EFI/stela/stela.cfg")
		}
	}
	if profile.USBImage != "" {
		disk, diskErr := os.Stat(profile.Disk)
		media, mediaErr := os.Stat(profile.USBImage)
		if diskErr != nil || mediaErr != nil {
			return errors.Join(diskErr, mediaErr)
		}
		if os.SameFile(disk, media) {
			return errors.New("the installer image and writable virtual disk must be different files")
		}
	}
	return ensureStambhaMediaOutsideStage(vmDir, *profile)
}

func ensureStambhaMediaOutsideStage(vmDir string, profile stambhaProfile) error {
	stage := filepath.Join(vmDir, stambhaStagedMediaDir)
	paths := []string{profile.BootVolume, profile.USBImage, profile.Disk}
	conflicts := func(root, selected string) bool {
		return selected != "" && stambhaPathWithin(root, selected)
	}
	for _, path := range paths {
		if conflicts(stage, path) {
			return errors.New("select boot media and a virtual disk outside the VM's boot-media folder")
		}
	}
	info, err := os.Lstat(stage)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("the VM's boot-media folder must be a regular directory")
	}
	realStage, err := filepath.EvalSymlinks(stage)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		realPath, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if conflicts(realStage, realPath) {
			return errors.New("select boot media and a virtual disk outside the VM's boot-media folder")
		}
	}
	return nil
}

// Reject an unavailable uplink before an expensive restore is prepared.
func (d *StambhaDriver) ValidateCreate(ctx context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	dir, err := d.directory(req.Name)
	if err != nil {
		return []driver.ValidationIssue{{Field: "name", Message: err.Error()}}
	}
	if req.Dir != "" {
		return []driver.ValidationIssue{{Field: "dir", Message: "Stambha stores its VM profile in the data folder"}}
	}
	profile, err := stambhaOptions(req.Options)
	if err == nil {
		if err := d.checkUplink(ctx, profile); err != nil {
			return []driver.ValidationIssue{{Field: "bridge_uplink", Message: err.Error()}}
		}
		if profile.RestoreIPSW != "" {
			if err := d.validateRestoreSource(profile); err != nil {
				return []driver.ValidationIssue{{Field: "restore_ipsw", Message: err.Error()}}
			}
			return nil
		}
		err = stambhaValidateMedia(dir, &profile)
	}
	if err != nil {
		field := "boot_volume"
		if strings.Contains(strings.ToLower(err.Error()), "memory") {
			field = "memory"
		}
		return []driver.ValidationIssue{{Field: field, Message: err.Error()}}
	}
	return nil
}

// Save the NIC identity with the profile so restore continuations use the same MAC.
func (d *StambhaDriver) Create(ctx context.Context, req driver.CreateRequest, stdout, stderr io.Writer) error {
	if issues := d.ValidateCreate(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	profile, _ := stambhaOptions(req.Options)
	profile.ensureBridgeMAC()
	dir, _ := d.directory(req.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	release, err := lockStambhaDir(dir)
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Lstat(filepath.Join(dir, stambhaProfileName)); err == nil {
		return fmt.Errorf("Stambha VM %q already exists", req.Name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if profile.RestoreIPSW != "" {
		if err := d.prepareRestore(ctx, dir, &profile, stdout, stderr); err != nil {
			return err
		}
	}
	if err := stambhaValidateMedia(dir, &profile); err != nil {
		return err
	}
	if err := driver.WriteOwnerDriver(dir, d.ID()); err != nil {
		return err
	}
	if err := driver.WriteVMRecord(dir, stambhaProfileName, profile); err != nil {
		_ = os.Remove(filepath.Join(dir, driver.OwnerMarkerFile))
		return err
	}
	if stdout != nil {
		fmt.Fprintf(stdout, "Created %s\n", req.Name)
	}
	return nil
}

func readStambhaProfile(dir string) (stambhaProfile, error) {
	var profile stambhaProfile
	raw, err := os.ReadFile(filepath.Join(dir, stambhaProfileName))
	if err == nil {
		err = json.Unmarshal(raw, &profile)
	}
	return profile, err
}

// RelocateProfiles updates the host paths in copies of registered Stambha VMs.
// StelaArgs is guest firmware input written to EFI/stela/stela.cfg.
func RelocateProfiles(ctx context.Context, cfg *config.Config, move func(string) string) error {
	root := stambhaRoot(*cfg)
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range dirs {
		dir := filepath.Join(root, entry.Name())
		if !entry.IsDir() || driver.ReadOwnerDriver(dir) != StambhaDriverID {
			continue
		}
		profile, err := readStambhaProfile(dir)
		if err != nil {
			return err
		}
		next := profile
		next.Disk, next.USBImage = move(profile.Disk), move(profile.USBImage)
		next.GPU, next.BootVolume = move(profile.GPU), move(profile.BootVolume)
		if !reims.IsWindowsRawDevicePath(profile.Disk) && profile.Disk != "" {
			if err := reims.RelocateBackingChain(ctx, cfg, profile.Disk, next.Disk, move); err != nil {
				return err
			}
		}
		if next != profile {
			if err := driver.WriteVMRecord(dir, stambhaProfileName, next); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *StambhaDriver) Phase(ctx context.Context, name string) (string, error) {
	info, err := d.Show(ctx, name)
	if err != nil {
		return "", err
	}
	if info.Phase != "" {
		return info.Phase, nil
	}
	return driver.PhaseNormal, nil
}

func (d *StambhaDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	items, err := os.ReadDir(stambhaRoot(d.config()))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []driver.VMInfo
	for _, item := range items {
		if !item.IsDir() {
			continue
		}
		info, err := d.Show(ctx, item.Name())
		if err == nil {
			found = append(found, info)
		}
	}
	return found, nil
}

// Inventory lists registered Stambha VMs under dataRoot (including their live
// process state) even when the Stambha driver plugin is inactive. Unlike List,
// a registered directory whose profile cannot be read still inspects
// stambha-process.json and reports running/broken so safety checks (such as
// data-root migration) fail closed rather than silently skipping the VM.
func Inventory(dataRoot string) ([]driver.VMInfo, error) {
	if strings.TrimSpace(dataRoot) == "" {
		return nil, nil
	}
	cfg := config.Config{DataRoot: dataRoot}
	root := stambhaRoot(cfg)
	items, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	d := NewStambhaDriver(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	ctx := context.Background()
	var found []driver.VMInfo
	for _, item := range items {
		if !item.IsDir() {
			continue
		}
		if info, showErr := d.Show(ctx, item.Name()); showErr == nil {
			found = append(found, info)
			continue
		}
		dir := filepath.Join(root, item.Name())
		proc, procErr := stambhaLiveProcess(dir)
		if procErr == nil && proc.PID != 0 {
			pid := proc.PID
			found = append(found, driver.VMInfo{
				Name:      item.Name(),
				DriverID:  StambhaDriverID,
				State:     "running",
				PID:       &pid,
				Directory: dir,
			})
			continue
		}
		if procErr != nil || stambhaHasMarkerFile(dir) {
			found = append(found, driver.VMInfo{
				Name:      item.Name(),
				DriverID:  StambhaDriverID,
				State:     "broken",
				Directory: dir,
			})
		}
	}
	return found, nil
}

func stambhaHasMarkerFile(dir string) bool {
	for _, name := range []string{stambhaProfileName, stambhaProcessRecord} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil || !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// Expose bridge selection only for guests with a managed network device.
func (d *StambhaDriver) Show(_ context.Context, name string) (driver.VMInfo, error) {
	dir, err := d.directory(name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	profile, err := readStambhaProfile(dir)
	if err != nil {
		return driver.VMInfo{}, err
	}
	proc, err := stambhaLiveProcess(dir)
	state := "stopped"
	var pid *int
	if err != nil {
		state = "broken"
	} else if proc.PID != 0 {
		state = "running"
		pid = &proc.PID
	}
	phase, ready, installData := inspectStambhaInstallState(dir, profile, state == "running")
	driverData := map[string]any{
		"boot_volume": profile.BootVolume,
		"usb_image":   profile.USBImage,
		"media_bus":   profile.MediaBus,
		"raw_disk":    profile.Disk,
		"memory":      fmt.Sprintf("%dM", profile.MemoryMiB),
		"cpus":        profile.CPUs,
		"display":     profile.Display,
		"accelerator": profile.Accel,
		"hosted_gpu":  profile.HostedGPU,
		"gpu":         profile.GPU,
		"stela_args":  profile.StelaArgs,
		"serial_log":  filepath.Join(dir, "serial.log"),
	}
	if profile.GuestNet || profile.Restore != nil {
		driverData["bridge_uplink"] = profile.BridgeUplink
	}
	for k, v := range installData {
		driverData[k] = v
	}
	headless := state == "running" && (proc.Headless || !profile.Display)
	return driver.VMInfo{Name: name, DriverID: d.ID(), State: state, Headless: headless, PID: pid, CPUs: profile.CPUs,
		Memory: fmt.Sprintf("%dM", profile.MemoryMiB), DiskSummary: profile.Disk, DiskPath: profile.Disk, Directory: dir,
		GuestOS:      &driver.GuestOSInfo{Family: driver.GuestFamilyMacOS, Arch: "arm64"},
		Phase:        phase,
		Ready:        ready,
		Capabilities: d.Capabilities(), DriverData: driverData}, nil
}

func (d *StambhaDriver) ValidateSet(ctx context.Context, req driver.SetRequest) []driver.ValidationIssue {
	info, err := d.Show(ctx, req.Name)
	if err == nil && info.State != "stopped" {
		err = errors.New("stop the Stambha VM before editing it")
	}
	if err == nil {
		_, err = d.updatedProfile(info.Directory, req.Changes)
	}
	if err != nil {
		return []driver.ValidationIssue{{Field: "settings", Message: err.Error()}}
	}
	return nil
}

// Preserve bridge settings on unrelated edits, even if the pinned adapter is offline.
func (d *StambhaDriver) updatedProfile(dir string, changes map[string]any) (stambhaProfile, error) {
	profile, err := readStambhaProfile(dir)
	if err != nil {
		return profile, err
	}
	options := map[string]any{
		"bridge_uplink": profile.BridgeUplink,
		"boot_volume":   profile.BootVolume,
		"usb_image":     profile.USBImage,
		"raw_disk":      profile.Disk,
		"memory":        fmt.Sprintf("%dM", profile.MemoryMiB),
		"cpus":          profile.CPUs,
		"display":       profile.Display,
		"accelerator":   profile.Accel,
		"media_bus":     profile.MediaBus,
		"hosted_gpu":    profile.HostedGPU,
		"gpu":           profile.GPU,
		"stela_args":    profile.StelaArgs,
	}
	for key, value := range changes {
		if _, ok := options[key]; !ok {
			return profile, fmt.Errorf("unknown Stambha setting %q", key)
		}
		if profile.Restore != nil && (key == "boot_volume" || key == "usb_image" || key == "raw_disk" || key == "media_bus") {
			return profile, errors.New("installation media cannot be changed while ARM macOS installation is pending")
		}
		options[key] = value
	}
	updated, err := stambhaOptions(options)
	if err == nil && profile.Restore != nil && updated.MemoryMiB < stambhaMinIPSWMemoryGB*1024 {
		err = errors.New("ARM macOS IPSW installation requires at least 12 GB of VM memory")
	}
	if err == nil {
		updated.Restore, updated.InstallState, updated.GuestNet = profile.Restore, profile.InstallState, profile.GuestNet
		updated.BridgeMAC = profile.BridgeMAC
		updated.ensureBridgeMAC()
		err = stambhaValidateMedia(dir, &updated)
	}
	return updated, err
}

// Recheck a changed uplink while holding the VM lock, before replacing the profile.
func (d *StambhaDriver) Set(ctx context.Context, req driver.SetRequest, _, _ io.Writer) error {
	return d.withVM(req.Name, func(dir string, proc stambhaProcess) error {
		if proc.PID != 0 {
			return errors.New("stop the Stambha VM before editing it")
		}
		profile, err := d.updatedProfile(dir, req.Changes)
		if err != nil {
			return err
		}
		if _, changed := req.Changes["bridge_uplink"]; changed {
			if err := d.checkUplink(ctx, profile); err != nil {
				return err
			}
		}
		return driver.WriteVMRecord(dir, stambhaProfileName, profile)
	})
}
