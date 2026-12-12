package stambhadriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func resolveStambhaRuntime(cfg *config.Config) (rt.Installed, error) {
	list, err := rt.ListByKind(cfg, StambhaRuntimeKind)
	if err != nil {
		return rt.Installed{}, err
	}
	var firstError error
	for _, inst := range list {
		if err := rt.CheckCompatibility(StambhaRuntimeKind, stambhaAPI, inst); err != nil {
			if firstError == nil {
				firstError = err
			}
			continue
		}
		valid := true
		for _, rel := range StambhaRuntimeFiles() {
			info, err := os.Stat(filepath.Join(inst.Dir, filepath.FromSlash(rel)))
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				if firstError == nil {
					firstError = fmt.Errorf("Stambha runtime %s is missing %s", inst.Commit, rel)
				}
				valid = false
				break
			}
		}
		if valid {
			return inst, nil
		}
	}
	if firstError != nil {
		return rt.Installed{}, firstError
	}
	return rt.Installed{}, fmt.Errorf("import a Stambha ARM64 runtime before starting this VM: %w", rt.ErrNoActiveRuntime)
}

func (d *StambhaDriver) launchPlan(ctx context.Context, vmDir string, profile stambhaProfile) (stambhaPlan, []string, string, string, error) {
	cfg := d.config()
	inst, err := resolveStambhaRuntime(&cfg)
	if err != nil {
		return stambhaPlan{}, nil, "", "", err
	}
	engine := filepath.Join(inst.Dir, stambhaEnginePath)
	qemu := filepath.Join(inst.Dir, stambhaQEMUPath)
	qemuShareDir := filepath.Join(inst.Dir, "qemu", "share")
	if info, err := os.Stat(filepath.Join(qemuShareDir, "qemu")); err == nil && info.IsDir() {
		qemuShareDir = filepath.Join(qemuShareDir, "qemu")
	}
	qemuBinDir := filepath.Dir(qemu)
	firmware := filepath.Join(inst.Dir, stambhaFirmwareCode)
	vars := filepath.Join(inst.Dir, stambhaFirmwareVars)
	args := []string{"boot-plan", "--qemu", qemu, "--firmware-code", firmware,
		"--firmware-vars", vars, "--vm-dir", vmDir, "--memory-mib", strconv.Itoa(profile.MemoryMiB), "--cpus", strconv.Itoa(profile.CPUs)}
	if (profile.BootVolume == "") == (profile.USBImage == "") {
		return stambhaPlan{}, nil, "", "", errors.New("select one Stambha boot media directory or RAW USB image")
	}
	bootVol := profile.BootVolume
	if bootVol != "" {
		staged, err := stageStambhaBootVolume(bootVol, vmDir, filepath.Join(inst.Dir, stambhaEFIPath), profile)
		if err != nil {
			return stambhaPlan{}, nil, "", "", fmt.Errorf("stage Stambha boot media: %w", err)
		}
		bootVol = staged
	}
	if bootVol != "" {
		args = append(args, "--boot-volume", bootVol)
	}
	if profile.USBImage != "" {
		args = append(args, "--usb-image", profile.USBImage)
	}
	if profile.Disk != "" {
		args = append(args, "--disk", profile.Disk)
	}
	// Under hosted GPU, Reims owns the native Vulkan window and requires QEMU -display none.
	if profile.Display && !profile.HostedGPU {
		args = append(args, "--display")
	}
	env := rt.BuildChildEnv(&cfg, inst)
	cmd := exec.CommandContext(ctx, engine, args...)
	host.HideConsole(cmd)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return stambhaPlan{}, nil, "", "", fmt.Errorf("prepare Stambha boot: %w", err)
	}
	var plan stambhaPlan
	if err := json.Unmarshal(out, &plan); err != nil {
		return plan, nil, "", "", fmt.Errorf("decode Stambha launch plan: %w", err)
	}
	if plan.API != stambhaAPI || !sameStambhaPath(plan.Exe, qemu) || !sameStambhaPath(plan.Dir, vmDir) ||
		!sameStambhaPath(plan.Serial, filepath.Join(vmDir, "serial.log")) || len(plan.Args) == 0 {
		return plan, nil, "", "", errors.New("invalid Stambha launch plan")
	}
	return plan, env, qemuBinDir, qemuShareDir, nil
}

func inspectStambhaImage(ctx context.Context, qemuImg, path string, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, qemuImg, "info", "--output=json", path)
	host.HideConsole(cmd)
	cmd.Env = env
	raw, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("inspect Stambha disk %s: %w", filepath.Base(path), err)
	}
	return parseStambhaImageInfo(raw)
}

func parseStambhaImageInfo(raw []byte) (string, error) {
	var image struct {
		Format string `json:"format"`
		Size   uint64 `json:"virtual-size"`
	}
	if err := json.Unmarshal(raw, &image); err != nil {
		return "", fmt.Errorf("decode QEMU disk information: %w", err)
	}
	if image.Format != "raw" && image.Format != "qcow2" {
		return "", fmt.Errorf("expected a RAW or QCOW2 disk, got %q", image.Format)
	}
	if image.Size == 0 {
		return "", errors.New("the virtual disk is empty")
	}
	return image.Format, nil
}

// Build the primary NIC once so a bridge never leaves a second NAT route behind.
func rewriteStambhaArgs(rawArgs []string, profile stambhaProfile, qemuShareDir string, diskIsQcow2 bool, qmpSock string, bridge *vmstart.BridgeRequest) []string {
	out := make([]string, 0, len(rawArgs)+16)
	for i := 0; i < len(rawArgs); i++ {
		flag := rawArgs[i]
		if i+1 < len(rawArgs) {
			val := rawArgs[i+1]
			switch flag {
			case "-machine":
				// Stambha uses HPET for PCI startup delays when the hypervisor
				// supplies no invariant TSC. In hosted GPU mode, back outer RAM with
				// a shareable Windows section so reims-graphics-pci can install the
				// guest DRAM map for zero-copy SURFACE_PAGES / MapViewOfFile3.
				val = strings.Replace(val, ",hpet=off,", ",hpet=on,", 1)
				if profile.HostedGPU && profile.MemoryMiB > 0 && !strings.Contains(val, "memory-backend=") {
					val += ",memory-backend=ram"
				}
				out = append(out, flag, val)
				i++
				continue
			case "-accel":
				if profile.Accel == "whpx" {
					val = "whpx,kernel-irqchip=off"
				}
				out = append(out, flag, val)
				i++
				continue
			case "-cpu":
				if profile.Accel == "whpx" {
					val = "host"
				}
				out = append(out, flag, val)
				i++
				continue
			case "-display":
				if profile.HostedGPU {
					val = "none"
				} else if val == "sdl" {
					val = "gtk"
				}
				out = append(out, flag, val)
				i++
				continue
			case "-drive":
				if diskIsQcow2 && strings.Contains(val, "id=guest,") {
					val = strings.Replace(val, "format=raw,", "format=qcow2,l2-cache-size=16M,", 1)
				}
				out = append(out, flag, val)
				i++
				continue
			case "-device":
				if profile.HostedGPU {
					if strings.HasPrefix(val, "isa-debug-exit,") || val == "VGA" || val == "virtio-keyboard-pci" || val == "virtio-tablet-pci" {
						i++
						continue
					}
				}
				if profile.MediaBus == "nvme" && strings.HasPrefix(val, "usb-storage,drive=volume,") {
					val = "nvme,drive=volume,serial=STELAMEDIA,bootindex=0"
				}
				out = append(out, flag, val)
				i++
				continue
			}
		}
		out = append(out, flag)
	}
	if profile.HostedGPU {
		if profile.MemoryMiB > 0 {
			out = append(out, "-object", fmt.Sprintf("memory-backend-ram,id=ram,size=%dM,share=on", profile.MemoryMiB))
		}
		out = append(out,
			"-device", "VGA,id=stela-console",
			"-device", "virtio-keyboard-pci",
			"-device", "virtio-tablet-pci",
			"-device", "reims-graphics-pci,id=gfx,x-hosted-arm64=on",
		)
	} else if !profile.Display {
		out = append(out, "-device", "VGA")
	}
	if bridge != nil && profile.Restore == nil && profile.GuestNet {
		out = append(out, "-netdev", "stream,id=stela-net,server=off,addr.type=unix,addr.path="+reims.EscapeQEMUOptPath(bridge.SocketPath)+",reconnect-ms=1000",
			"-device", "virtio-net-pci,netdev=stela-net,romfile=,mac="+bridge.GuestMAC,
			"-pidfile", filepath.Join(bridge.VMDir, "qemu.pid"))
	} else if profile.Restore != nil || profile.GuestNet {
		out = append(out, "-netdev", "user,id=stela-net", "-device", "virtio-net-pci,netdev=stela-net,romfile=")
	}
	if profile.Restore != nil {
		// Restart through the client after restore so the installer cannot
		// boot again and erase the disk it just prepared.
		out = append(out, "-no-reboot")
	}
	if qemuShareDir != "" {
		out = append(out, "-L", qemuShareDir)
	}
	if qmpSock != "" {
		out = append(out, "-qmp", "unix:"+strings.ReplaceAll(qmpSock, ",", ",,")+",server=on,wait=off")
	}
	return out
}

func applyStambhaEnv(baseEnv []string, qemuBinDir string, profile stambhaProfile, recommendedICD string) []string {
	out := make([]string, 0, len(baseEnv)+6)
	hasVulkanOverride := false
	for _, kv := range baseEnv {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		if strings.EqualFold(k, "VK_ICD_FILENAMES") || strings.EqualFold(k, "VK_DRIVER_FILES") ||
			strings.EqualFold(k, "MESA_VK_DEVICE_SELECT") || strings.EqualFold(k, "VK_LOADER_DEVICE_SELECT") {
			hasVulkanOverride = true
		}
	}

	dropKeys := map[string]bool{}
	setKeys := map[string]string{}
	if profile.HostedGPU {
		if !profile.Display {
			setKeys["REIMS_VGPU_WINDOW"] = "0"
		} else {
			dropKeys["REIMS_VGPU_WINDOW"] = true
		}
		switch {
		case stambhaPCIDeviceID.MatchString(profile.GPU):
			id := strings.ToLower(profile.GPU)
			setKeys["MESA_VK_DEVICE_SELECT"] = id
			setKeys["VK_LOADER_DEVICE_SELECT"] = id
			dropKeys["VK_ICD_FILENAMES"] = true
			dropKeys["VK_DRIVER_FILES"] = true
		case strings.HasSuffix(strings.ToLower(profile.GPU), ".json"):
			setKeys["VK_ICD_FILENAMES"] = profile.GPU
			setKeys["VK_DRIVER_FILES"] = profile.GPU
			dropKeys["MESA_VK_DEVICE_SELECT"] = true
			dropKeys["VK_LOADER_DEVICE_SELECT"] = true
		case recommendedICD != "" && !hasVulkanOverride:
			setKeys["VK_ICD_FILENAMES"] = recommendedICD
			setKeys["VK_DRIVER_FILES"] = recommendedICD
		}
	}

	seenPath := false
	for _, kv := range baseEnv {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		v := kv[idx+1:]
		if strings.EqualFold(k, "PATH") {
			if qemuBinDir != "" {
				out = append(out, k+"="+qemuBinDir+string(os.PathListSeparator)+v)
			} else {
				out = append(out, kv)
			}
			seenPath = true
			continue
		}
		skip := false
		for dk := range dropKeys {
			if strings.EqualFold(k, dk) {
				skip = true
				break
			}
		}
		for sk := range setKeys {
			if strings.EqualFold(k, sk) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, kv)
		}
	}
	if !seenPath && qemuBinDir != "" {
		out = append(out, "PATH="+qemuBinDir)
	}
	for _, k := range []string{"REIMS_VGPU_WINDOW", "MESA_VK_DEVICE_SELECT", "VK_LOADER_DEVICE_SELECT", "VK_ICD_FILENAMES", "VK_DRIVER_FILES"} {
		if v, ok := setKeys[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func stageStambhaBootVolume(srcDir, vmDir, runtimeEFI string, profile stambhaProfile) (string, error) {
	dstDir := filepath.Join(vmDir, stambhaStagedMediaDir)
	profile.BootVolume = srcDir
	if err := ensureStambhaMediaOutsideStage(vmDir, profile); err != nil {
		return "", err
	}
	// A source directory must never contain the staging destination or be inside it.
	if stambhaPathWithin(srcDir, dstDir) || stambhaPathWithin(dstDir, srcDir) {
		return "", errors.New("choose a boot folder outside the VM's staging directory")
	}
	if err := os.RemoveAll(dstDir); err != nil {
		return "", err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(dstDir)
		}
	}()
	cfgRel := filepath.Join("EFI", "stela", "stela.cfg")
	efiRel := filepath.Join("EFI", "BOOT", "BOOTX64.EFI")
	err := filepath.WalkDir(srcDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		// Stela reads choices.cfg before stela.cfg. Only the staged copy must
		// use the VM-specific arguments; do not touch the original boot folder.
		if strings.EqualFold(rel, efiRel) || strings.EqualFold(rel, filepath.Join("EFI", "stela", "choices.cfg")) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		// Never hardlink stela.cfg because we rewrite it below; hardlink read-only EFI payloads when possible.
		if !strings.EqualFold(rel, cfgRel) {
			if linkErr := os.Link(path, target); linkErr == nil {
				return nil
			}
		}
		return copyStambhaFile(path, target)
	})
	if err != nil {
		return "", err
	}
	efiPath := filepath.Join(dstDir, efiRel)
	if err := os.MkdirAll(filepath.Dir(efiPath), 0o755); err != nil {
		return "", err
	}
	if err := copyStambhaFile(runtimeEFI, efiPath); err != nil {
		return "", err
	}
	cfgPath := filepath.Join(dstDir, cfgRel)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", err
	}
	flags := strings.TrimSpace(string(raw))
	combined := flags + " " + profile.StelaArgs
	var extra []string
	if profile.GuestNet && !stambhaHasFlag(combined, "--guest-network") {
		extra = append(extra, "--guest-network")
	}
	if profile.HostedGPU {
		if !stambhaHasFlag(combined, "--hosted-reims-base") {
			extra = append(extra, "--hosted-reims-base", stambhaHostedReimsBase)
		}
		if !stambhaHasFlag(combined, "--hosted-reims-irq") {
			extra = append(extra, "--hosted-reims-irq", stambhaHostedReimsIRQ)
		}
		if !stambhaHasFlag(combined, "--hosted-reims-irq-mode") {
			extra = append(extra, "--hosted-reims-irq-mode", stambhaHostedIRQMode)
		}
	}
	if profile.StelaArgs != "" {
		extra = append(extra, profile.StelaArgs)
	}
	if len(extra) > 0 {
		if flags != "" {
			flags += " "
		}
		flags += strings.Join(extra, " ")
	}
	if err := os.WriteFile(cfgPath, []byte(flags+"\n"), 0o644); err != nil {
		return "", err
	}
	complete = true
	return dstDir, nil
}

func stambhaHasFlag(args, key string) bool {
	for _, arg := range strings.Fields(args) {
		if arg == key || strings.HasPrefix(arg, key+"=") {
			return true
		}
	}
	return false
}

func stambhaPathWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func copyStambhaFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}
