package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestLinuxVGPUSettings(t *testing.T) {
	if got := linuxNormalizeGraphics("reims-vgpu"); got != "reims-vgpu" {
		t.Fatalf("normalize reims-vgpu = %q", got)
	}
	if got := linuxNormalizeGraphics("vgpu"); got != "reims-vgpu" {
		t.Fatalf("normalize vgpu = %q", got)
	}
	// reims-vgpu maps to a standard VGA display on Linux/Android guests
	// (no ReimsGraphics kext), so no reims-graphics-pci device is attached.
	dev := linuxGraphicsDevice("reims-vgpu", 1280, 720)
	if dev != "VGA,xres=1280,yres=720,xmax=1280,ymax=720" {
		t.Fatalf("reims-vgpu device = %q", dev)
	}

	root := t.TempDir()
	a := &App{cfg: &config.Config{DataRoot: root}}
	vmDir := filepath.Join(root, "vms", "androidvm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	icd := filepath.Join(root, "nvidia_icd.json")
	if err := os.WriteFile(icd, []byte(`{"ICD":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	conf := linuxVMConfig{Family: "android", Image: "android-x86-9", CPUs: 2, MemoryMiB: 2048, Resolution: "1280x720", Displays: 1}
	data, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(linuxVMTOML("androidvm", 2, 2048, "1280x720")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "disk.qcow2"), []byte("QFI\xfb"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := reims.RegisterVMDirectory(root, vmDir); err != nil {
		t.Fatal(err)
	}

	opts := reims.SetOpts{Name: "androidvm", Graphics: "reims-vgpu", GPU: icd}
	issues, ok := a.validateLinuxVMSet(opts)
	if !ok || len(issues) > 0 {
		t.Fatalf("validate issues=%+v ok=%v", issues, ok)
	}
	handled, err := a.applyLinuxVMSettings(opts)
	if err != nil || !handled {
		t.Fatalf("apply handled=%v err=%v", handled, err)
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, "linux-vm.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved linuxVMConfig
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Graphics != "reims-vgpu" || saved.GPU != icd {
		t.Fatalf("saved graphics=%q gpu=%q", saved.Graphics, saved.GPU)
	}
}
