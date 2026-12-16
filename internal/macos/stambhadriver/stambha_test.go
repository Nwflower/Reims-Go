package stambhadriver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestResolveStambhaRuntimeUsesCompleteCompatiblePackage(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "intel-runtime"}
	install := func(commit, api, builtAt string, complete bool) {
		t.Helper()
		dir := filepath.Join(cfg.RuntimesDir(), StambhaRuntimeKind, commit)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest, _ := json.Marshal(rt.Manifest{Commit: commit, Kind: StambhaRuntimeKind, RuntimeAPI: api, BuiltAt: builtAt})
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644); err != nil {
			t.Fatal(err)
		}
		if !complete {
			return
		}
		for _, rel := range StambhaRuntimeFiles() {
			path := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	install("working", stambhaAPI, "2026-12-01T00:00:00Z", true)
	install("incomplete", stambhaAPI, "2026-12-02T00:00:00Z", false)
	install("future-api", "2.0.0", "2026-12-03T00:00:00Z", true)
	got, err := resolveStambhaRuntime(&cfg)
	if err != nil || got.Commit != "working" {
		t.Fatalf("selected runtime = %q, err = %v", got.Commit, err)
	}
	d := NewStambhaDriver(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	if _, ok := d.CreateSchema().Properties["restore_ipsw"]; ok {
		t.Fatal("offered IPSW creation without an installer")
	}
	if err := os.WriteFile(filepath.Join(got.Dir, stambhaInstallTool), []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	schema := d.CreateSchema()
	for _, field := range []string{"restore_ipsw", "development_restore", "boot_volume", "raw_disk"} {
		if _, ok := schema.Properties[field]; !ok {
			t.Fatalf("missing creation field %q after importing the installer", field)
		}
	}
	if _, ok := d.SettingsSchema().Properties["restore_ipsw"]; ok {
		t.Fatal("installer must not be offered when editing an existing VM")
	}
}

func TestResolveStambhaRuntimeReportsNewestRejection(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "intel-runtime"}
	if _, err := resolveStambhaRuntime(&cfg); !errors.Is(err, rt.ErrNoActiveRuntime) {
		t.Fatalf("empty runtime error = %v, want ErrNoActiveRuntime", err)
	}

	install := func(commit, api, builtAt string, omit ...string) {
		t.Helper()
		dir := filepath.Join(cfg.RuntimesDir(), StambhaRuntimeKind, commit)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest, err := json.Marshal(rt.Manifest{Commit: commit, Kind: StambhaRuntimeKind, RuntimeAPI: api, BuiltAt: builtAt})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644); err != nil {
			t.Fatal(err)
		}
		for _, rel := range StambhaRuntimeFiles() {
			if slices.Contains(omit, rel) {
				continue
			}
			path := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	install("newest-compatible-missing-efi", stambhaAPI, "2026-12-03T00:00:00Z", stambhaEFIPath)
	install("older-incompatible", "2.0.0", "2026-12-02T00:00:00Z")

	got, err := resolveStambhaRuntime(&cfg)
	if err == nil {
		t.Fatalf("unexpectedly resolved runtime %q", got.Commit)
	}
	if errors.Is(err, rt.ErrNoActiveRuntime) {
		t.Fatalf("error = %v, did not expect ErrNoActiveRuntime when Stambha packages exist", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "newest-compatible-missing-efi") || !strings.Contains(msg, "firmware/stambha.efi") {
		t.Fatalf("error = %q, want newest-compatible-missing-efi and firmware/stambha.efi", msg)
	}
	if strings.Contains(msg, "older-incompatible") {
		t.Fatalf("error = %q, must not report older-incompatible", msg)
	}
}

func TestStambhaSocketPathUsesBoundedPerUserFallback(t *testing.T) {
	volume := filepath.VolumeName(t.TempDir())
	root := volume + string(os.PathSeparator)
	cache := filepath.Join(root, "cache")
	vmDir := filepath.Join(root, strings.Repeat("字", 42), "data", "stambha", "vms", "arm")
	otherVMDir := filepath.Join(root, strings.Repeat("字", 42), "other", "stambha", "vms", "arm")
	longTemp := filepath.Join(root, strings.Repeat("l", 100), "tmp")
	sock, err := stambhaSocketPath(vmDir, longTemp, cache)
	if err != nil || !stambhaPathWithin(cache, sock) || len(sock) > 103 {
		t.Fatalf("socket = %q, length = %d, err = %v", sock, len(sock), err)
	}
	other, err := stambhaSocketPath(otherVMDir, longTemp, cache)
	if err != nil || other == sock {
		t.Fatalf("different data root shares socket %q, err = %v", other, err)
	}
	if _, err := stambhaSocketPath(vmDir, longTemp); err == nil {
		t.Fatal("expected a clear error when no bounded socket is available")
	}
}

func TestStambhaRejectsWritableDiskInStageBeforeCleanup(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	d := NewStambhaDriver(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	vmDir, err := d.directory("arm")
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(vmDir, stambhaStagedMediaDir)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(stage, "disk.qcow2")
	if err := os.WriteFile(disk, []byte("keep this disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	boot := t.TempDir()
	bootConfig := filepath.Join(boot, "EFI", "stela", "stela.cfg")
	if err := os.MkdirAll(filepath.Dir(bootConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bootConfig, []byte("--system\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	profile := stambhaProfile{BootVolume: boot, Disk: disk}
	if err := stambhaValidateMedia(vmDir, &profile); err == nil {
		t.Fatal("accepted disk inside staging")
	}
	if _, err := stageStambhaBootVolume(boot, vmDir, "", profile); err == nil {
		t.Fatal("allowed staging with an attached disk inside it")
	}
	if err := driver.WriteVMRecord(vmDir, stambhaProfileName, profile); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(context.Background(), "arm", false, nil, nil); err == nil {
		t.Fatal("allowed deleting an old profile with an attached disk inside its stage")
	}
	raw, err := os.ReadFile(disk)
	if err != nil || string(raw) != "keep this disk" {
		t.Fatalf("disk = %q, err = %v", raw, err)
	}
}

func TestStambhaRejectsSymlinkedDiskInStage(t *testing.T) {
	vmDir := t.TempDir()
	stage := filepath.Join(vmDir, stambhaStagedMediaDir)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(stage, "disk.qcow2")
	if err := os.WriteFile(disk, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias.qcow2")
	if err := os.Symlink(disk, alias); err != nil {
		t.Skipf("could not create symlink: %v", err)
	}
	if err := ensureStambhaMediaOutsideStage(vmDir, stambhaProfile{Disk: alias}); err == nil {
		t.Fatal("accepted a disk alias that resolves inside staging")
	}
}

func TestStambhaDiskOwnersRejectsRunningWritableHardlink(t *testing.T) {
	dir := t.TempDir()
	disk, alias := filepath.Join(dir, "system.qcow2"), filepath.Join(dir, "alias.qcow2")
	if err := os.WriteFile(disk, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(disk, alias); err != nil {
		t.Skipf("could not create hardlink: %v", err)
	}
	vm := driver.VMInfo{Name: "other", State: "running", DiskPath: alias}
	if err := checkStambhaDiskOwners("arm", disk, []driver.VMInfo{vm}); err == nil {
		t.Fatal("accepted a hardlink of a disk already in use")
	}
	vm.State = "stopped"
	if err := checkStambhaDiskOwners("arm", disk, []driver.VMInfo{vm}); err != nil {
		t.Fatal(err)
	}
}

func TestStambhaRewriteArgsHostedGPUAndQcow2(t *testing.T) {
	rawArgs := []string{
		"-accel", "tcg,thread=multi",
		"-cpu", "max,vendor=GenuineIntel",
		"-nodefaults",
		"-device", "isa-debug-exit,iobase=0xf4,iosize=4",
		"-machine", "q35,smm=off,sata=off,usb=off,smbus=off,hpet=off,i8042=off,vmport=off",
		"-display", "sdl",
		"-device", "VGA",
		"-device", "virtio-keyboard-pci",
		"-device", "virtio-tablet-pci",
		"-drive", "if=none,id=guest,format=raw,file=D:\\vm\\disk.qcow2",
		"-device", "nvme,drive=guest,serial=STELAANS",
	}
	profile := stambhaProfile{
		Accel:     "whpx",
		Display:   true,
		HostedGPU: true,
		MemoryMiB: 16384,
	}
	got := rewriteStambhaArgs(rawArgs, profile, `D:\rt\qemu\share`, true, `D:\vm\qmp.sock`, nil)

	assertArgPair(t, got, "-accel", "whpx,kernel-irqchip=off")
	assertArgPair(t, got, "-cpu", "host")
	assertArgPair(t, got, "-display", "none")
	assertArgPair(t, got, "-machine", "q35,smm=off,sata=off,usb=off,smbus=off,hpet=on,i8042=off,vmport=off,memory-backend=ram")
	assertArgPair(t, got, "-object", "memory-backend-ram,id=ram,size=16384M,share=on")
	assertArgPair(t, got, "-drive", "if=none,id=guest,format=qcow2,l2-cache-size=16M,file=D:\\vm\\disk.qcow2")
	assertArgPair(t, got, "-L", `D:\rt\qemu\share`)
	assertArgPair(t, got, "-device", "VGA,id=stela-console")
	assertArgPair(t, got, "-device", "virtio-keyboard-pci")
	assertArgPair(t, got, "-device", "virtio-tablet-pci")
	assertArgPair(t, got, "-device", "reims-graphics-pci,id=gfx,x-hosted-arm64=on")
	assertArgPair(t, got, "-qmp", `unix:D:\vm\qmp.sock,server=on,wait=off`)

	for _, a := range got {
		if strings.HasPrefix(a, "isa-debug-exit,") {
			t.Fatalf("isa-debug-exit must be stripped in hosted GPU mode: %v", got)
		}
		if a == "VGA" {
			t.Fatalf("bare VGA must be replaced by VGA,id=stela-console: %v", got)
		}
	}
	if countArg(got, "virtio-keyboard-pci") != 1 || countArg(got, "virtio-tablet-pci") != 1 {
		t.Fatalf("virtio input devices must appear exactly once: %v", got)
	}
}

func TestStambhaRewriteArgsLegacyPreserved(t *testing.T) {
	rawArgs := []string{
		"-accel", "tcg,thread=multi",
		"-cpu", "max,vendor=GenuineIntel",
		"-device", "isa-debug-exit,iobase=0xf4,iosize=4",
		"-machine", "q35,hpet=off,vmport=off",
		"-display", "none",
		"-device", "usb-storage,drive=volume,serial=STELAUSBIMAGE,bus=host-usb.0,bootindex=0",
		"-drive", "if=none,id=guest,format=raw,file=D:\\vm\\disk.img",
	}
	profile := stambhaProfile{
		Accel:     "tcg",
		MediaBus:  "nvme",
		Display:   false,
		HostedGPU: false,
	}
	got := rewriteStambhaArgs(rawArgs, profile, `D:\rt\qemu\share`, false, `D:\vm\qmp.sock`, nil)

	assertArgPair(t, got, "-accel", "tcg,thread=multi")
	assertArgPair(t, got, "-cpu", "max,vendor=GenuineIntel")
	assertArgPair(t, got, "-device", "isa-debug-exit,iobase=0xf4,iosize=4")
	assertArgPair(t, got, "-device", "nvme,drive=volume,serial=STELAMEDIA,bootindex=0")
	assertArgPair(t, got, "-drive", "if=none,id=guest,format=raw,file=D:\\vm\\disk.img")
	assertArgPair(t, got, "-device", "VGA")
	if slices.Contains(got, "reims-graphics-pci,id=gfx,x-hosted-arm64=on") {
		t.Fatalf("legacy mode must not attach hosted Reims GPU: %v", got)
	}
	if slices.Contains(got, "-object") {
		t.Fatalf("legacy mode must not attach shared RAM memory-backend: %v", got)
	}
}

func TestStambhaNonHostedDisplayUsesPackagedGTK(t *testing.T) {
	args := rewriteStambhaArgs([]string{"-display", "sdl"}, stambhaProfile{Display: true}, "", false, "", nil)
	assertArgPair(t, args, "-display", "gtk")
}

func TestParseStambhaImageInfo(t *testing.T) {
	for _, format := range []string{"raw", "qcow2"} {
		raw, _ := json.Marshal(map[string]any{"format": format, "virtual-size": 65536})
		if got, err := parseStambhaImageInfo(raw); err != nil || got != format {
			t.Fatalf("format = %q, err = %v, want %q", got, err, format)
		}
	}
	raw, _ := json.Marshal(map[string]any{"format": "vhdx", "virtual-size": 65536})
	if _, err := parseStambhaImageInfo(raw); err == nil {
		t.Fatal("unexpectedly accepted VHDX")
	}
}

func TestStambhaApplyEnv(t *testing.T) {
	base := []string{"PATH=C:\\Windows\\System32", "REIMS_VGPU_WINDOW=0", "FOO=bar"}

	// Windowed hosted GPU with PCI VID:DID selector drops REIMS_VGPU_WINDOW=0 and sets Vulkan selectors.
	got := applyStambhaEnv(base, `D:\rt\qemu\bin`, stambhaProfile{HostedGPU: true, Display: true, GPU: "10DE:2231"}, `C:\rec.json`)
	if hasEnvKey(got, "REIMS_VGPU_WINDOW") {
		t.Fatalf("windowed hosted GPU should drop REIMS_VGPU_WINDOW: %v", got)
	}
	assertEnvVal(t, got, "MESA_VK_DEVICE_SELECT", "10de:2231")
	assertEnvVal(t, got, "VK_LOADER_DEVICE_SELECT", "10de:2231")
	if !strings.HasPrefix(getEnvVal(got, "PATH"), `D:\rt\qemu\bin`+string(os.PathListSeparator)) {
		t.Fatalf("PATH must prepend qemu/bin: %s", getEnvVal(got, "PATH"))
	}

	// Headless hosted GPU with auto GPU sets REIMS_VGPU_WINDOW=0 and recommended ICD.
	headless := applyStambhaEnv(base, `D:\rt\qemu\bin`, stambhaProfile{HostedGPU: true, Display: false, GPU: "auto"}, `C:\nv-vk64.json`)
	assertEnvVal(t, headless, "REIMS_VGPU_WINDOW", "0")
	assertEnvVal(t, headless, "VK_ICD_FILENAMES", `C:\nv-vk64.json`)
	assertEnvVal(t, headless, "VK_DRIVER_FILES", `C:\nv-vk64.json`)
}

func TestRelocateProfilesKeepsGuestBootArguments(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	vmDir := filepath.Join(stambhaRoot(*cfg), "guest")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(vmDir, StambhaDriverID); err != nil {
		t.Fatal(err)
	}
	oldBoot, newBoot := "/media/arm", "/new/media/arm"
	profile := stambhaProfile{BootVolume: oldBoot, StelaArgs: "--storage " + oldBoot}
	if err := driver.WriteVMRecord(vmDir, stambhaProfileName, profile); err != nil {
		t.Fatal(err)
	}
	move := func(path string) string {
		if path == oldBoot {
			return newBoot
		}
		return path
	}
	if err := RelocateProfiles(t.Context(), cfg, move); err != nil {
		t.Fatal(err)
	}
	got, err := readStambhaProfile(vmDir)
	if err != nil || got.BootVolume != newBoot || got.StelaArgs != profile.StelaArgs {
		t.Fatalf("relocated profile = %+v, err = %v", got, err)
	}
}

func TestStageStambhaBootVolumeDoesNotMutateSource(t *testing.T) {
	src := t.TempDir()
	vmDir := t.TempDir()
	efiPath := filepath.Join(src, "EFI", "BOOT", "BOOTX64.EFI")
	cfgPath := filepath.Join(src, "EFI", "stela", "stela.cfg")
	if err := os.MkdirAll(filepath.Dir(efiPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(efiPath, []byte("EFI-PAYLOAD"), 0o644); err != nil {
		t.Fatal(err)
	}
	origCfg := "--storage STELAANS:11111111-2222-3333-4444-555555555555\n"
	if err := os.WriteFile(cfgPath, []byte(origCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	choices := filepath.Join(filepath.Dir(cfgPath), "Choices.cfg")
	if err := os.WriteFile(choices, []byte("original choices"), 0o644); err != nil {
		t.Fatal(err)
	}
	runtimeEFI := filepath.Join(t.TempDir(), "stambha.efi")
	if err := os.WriteFile(runtimeEFI, []byte("RUNTIME-EFI"), 0o644); err != nil {
		t.Fatal(err)
	}

	staged, err := stageStambhaBootVolume(src, vmDir, runtimeEFI, stambhaProfile{
		HostedGPU: true,
		StelaArgs: "--tier2 on --tlbi-keep on",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(staged, "EFI", "stela", "Choices.cfg")); !os.IsNotExist(err) {
		t.Fatalf("conflicting boot menu was staged: %v", err)
	}
	if b, err := os.ReadFile(choices); err != nil || string(b) != "original choices" {
		t.Fatalf("source choices changed: %v", err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(staged, "EFI", "stela", "stela.cfg"))
	if err != nil {
		t.Fatal(err)
	}
	wantCfg := "--storage STELAANS:11111111-2222-3333-4444-555555555555 --hosted-reims-base 0x300000000 --hosted-reims-irq auto --hosted-reims-irq-mode poll --tier2 on --tlbi-keep on\n"
	if string(gotCfg) != wantCfg {
		t.Fatalf("staged stela.cfg = %q, want %q", string(gotCfg), wantCfg)
	}
	gotEFI, err := os.ReadFile(filepath.Join(staged, "EFI", "BOOT", "BOOTX64.EFI"))
	if err != nil || string(gotEFI) != "RUNTIME-EFI" {
		t.Fatalf("staged EFI = %q, err = %v", gotEFI, err)
	}
	sourceEFI, err := os.ReadFile(efiPath)
	if err != nil || string(sourceEFI) != "EFI-PAYLOAD" {
		t.Fatalf("source EFI = %q, err = %v", sourceEFI, err)
	}

	afterSrc, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterSrc) != origCfg {
		t.Fatalf("source stela.cfg was mutated: %q", string(afterSrc))
	}
}

func TestStambhaCreateSetShowHostedGPU(t *testing.T) {
	dataRoot := t.TempDir()
	mediaDir := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(filepath.Join(mediaDir, "EFI", "BOOT"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(mediaDir, "EFI", "stela", "stela.cfg")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("--system\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diskFile := filepath.Join(t.TempDir(), "guest.qcow2")
	if err := os.WriteFile(diskFile, []byte{'Q', 'F', 'I', 0xfb, 0, 0, 0, 3}, 0o644); err != nil {
		t.Fatal(err)
	}

	drv := NewStambhaDriver(func() config.Config { return config.Config{DataRoot: dataRoot} }, driver.ConsoleFrameImages{})
	ctx := context.Background()
	err := drv.Create(ctx, driver.CreateRequest{
		DriverID: StambhaDriverID,
		Name:     "arm-desktop",
		Options: map[string]any{
			"boot_volume": mediaDir,
			"raw_disk":    diskFile,
			"memory":      "16G",
			"cpus":        8,
			"accelerator": "whpx",
			"hosted_gpu":  true,
			"gpu":         "10de:2231",
			"display":     false,
			"stela_args":  "--tier2 on --tlbi-keep on",
		},
	}, nil, nil)
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	info, err := drv.Show(ctx, "arm-desktop")
	if err != nil {
		t.Fatalf("Show failed: %v", err)
	}
	if info.DriverData["hosted_gpu"] != true || info.DriverData["gpu"] != "10de:2231" || info.DriverData["stela_args"] != "--tier2 on --tlbi-keep on" {
		t.Fatalf("unexpected DriverData: %+v", info.DriverData)
	}

	if err := drv.Set(ctx, driver.SetRequest{Name: "arm-desktop", Changes: map[string]any{"gpu": "auto", "hosted_gpu": false}}, nil, nil); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(info.Directory, stambhaProfileName))
	if err != nil {
		t.Fatal(err)
	}
	var saved stambhaProfile
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.HostedGPU || saved.GPU != "auto" {
		t.Fatalf("unexpected saved profile: %+v", saved)
	}
}

func TestStambhaCapabilities(t *testing.T) {
	drv := NewStambhaDriver(nil, driver.ConsoleFrameImages{})
	caps := drv.Capabilities()
	for _, want := range []string{"guest.arm64", "serial_log", driver.CapAffinity} {
		if !slices.Contains(caps, want) {
			t.Fatalf("Capabilities() = %v, missing %q", caps, want)
		}
	}
}

func assertArgPair(t *testing.T, args []string, flag, want string) {
	t.Helper()
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == want {
			return
		}
	}
	t.Fatalf("missing arg pair %q %q in %v", flag, want, args)
}

func countArg(args []string, value string) int {
	n := 0
	for _, a := range args {
		if a == value {
			n++
		}
	}
	return n
}

func getEnvVal(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func hasEnvKey(env []string, key string) bool {
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

func assertEnvVal(t *testing.T, env []string, key, want string) {
	t.Helper()
	if got := getEnvVal(env, key); got != want {
		t.Fatalf("env %s = %q, want %q (env=%v)", key, got, want, env)
	}
}

type shutdownRecorder struct {
	commands []string
	onHold   func()
}

func (r *shutdownRecorder) Execute(command string, args any) error {
	data, err := json.Marshal(args)
	if err != nil {
		return err
	}
	r.commands = append(r.commands, command+" "+string(data))
	if command == "input-send-event" && len(r.commands) == 1 && r.onHold != nil {
		r.onHold()
	}
	return nil
}

func TestRequestStambhaShutdown(t *testing.T) {
	const hold = "input-send-event " + `{"events":[{"data":{"down":true,"key":{"data":"ctrl","type":"qcode"}},"type":"key"},{"data":{"down":true,"key":{"data":"alt","type":"qcode"}},"type":"key"},{"data":{"down":true,"key":{"data":"meta_l","type":"qcode"}},"type":"key"}]}`
	release := strings.ReplaceAll(hold, `"down":true`, `"down":false`)
	t.Run("holds all modifiers before one power pulse", func(t *testing.T) {
		qmp := &shutdownRecorder{}
		if err := requestStambhaShutdown(context.Background(), qmp); err != nil {
			t.Fatal(err)
		}
		if want := []string{hold, "system_powerdown null", release}; !slices.Equal(qmp.commands, want) {
			t.Fatalf("QMP commands = %v, want %v", qmp.commands, want)
		}
	})
	t.Run("cancellation prevents the power pulse", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		qmp := &shutdownRecorder{onHold: cancel}
		if err := requestStambhaShutdown(ctx, qmp); !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown error = %v, want context cancellation", err)
		}
		if !slices.Equal(qmp.commands, []string{hold, release}) {
			t.Fatalf("unexpected QMP commands after cancellation: %v", qmp.commands)
		}
	})
}
