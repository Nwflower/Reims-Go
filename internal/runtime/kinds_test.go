package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestKindRegistryAndCapabilities(t *testing.T) {
	kr := NewKindRegistry()
	if _, ok := kr.Get(DefaultKind); !ok {
		t.Fatal("missing builtin reims-vgpu kind")
	}
	if err := kr.Register(KindSpec{Kind: "qemu-ovmf", NameEn: "QEMU + OVMF", PluginID: "plugin.linux"}); err != nil {
		t.Fatalf("register kind: %v", err)
	}
	if len(kr.List()) != 2 {
		t.Fatalf("expected 2 kinds, got %d", len(kr.List()))
	}
	kr.Unregister("qemu-ovmf", "plugin.linux")
	if _, ok := kr.Get("qemu-ovmf"); ok {
		t.Fatal("expected qemu-ovmf to be unregistered")
	}

	// Legacy manifest infers capabilities from patches.
	m := Manifest{
		Commit: "abc1234",
		Patches: []Patch{
			{Name: "qemu-whpx-nested-virt-nonfatal.patch"},
			{Name: "qemu-whpx-win10-startup-ipis.patch"},
		},
	}
	if m.EffectiveKind() != DefaultKind {
		t.Fatalf("EffectiveKind = %q", m.EffectiveKind())
	}
	if !m.HasCapability("nested-virt-nonfatal") || !m.HasCapability("win10-startup-ipis") {
		t.Fatalf("expected inferred capabilities, got %v", m.EffectiveCapabilities())
	}
	fixedModeM := Manifest{Patches: []Patch{{Name: "reims-vgpu-display-fixed-mode.patch"}}}
	if !fixedModeM.HasCapability("display-fixed-mode") {
		t.Fatalf("expected display-fixed-mode capability, got %v", fixedModeM.EffectiveCapabilities())
	}

	// Buggy p2/p3 win32-unicode-input patch hash (issue #14) and empty hash must
	// not advertise the win32-unicode-input capability; fixed patch hashes and
	// explicit capability declarations must advertise it.
	for _, tc := range []struct {
		name string
		m    Manifest
		want bool
	}{
		{
			name: "buggy-p3-hash",
			m: Manifest{Patches: []Patch{{
				Name:   "reims-vgpu-win32-unicode-input.patch",
				SHA256: buggyWin32UnicodeInputPatchSHA256,
			}}},
			want: false,
		},
		{
			name: "missing-hash",
			m: Manifest{Patches: []Patch{{
				Name: "reims-vgpu-win32-unicode-input.patch",
			}}},
			want: false,
		},
		{
			name: "fixed-patch-hash",
			m: Manifest{Patches: []Patch{{
				Name:   "reims-vgpu-win32-unicode-input.patch",
				SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			}}},
			want: true,
		},
		{
			name: "explicit-capability",
			m:    Manifest{Capabilities: []string{"win32-unicode-input"}},
			want: true,
		},
	} {
		if got := tc.m.HasCapability("win32-unicode-input"); got != tc.want {
			t.Fatalf("%s: HasCapability(win32-unicode-input) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// vm-suspend requires all three runtime pieces (Win32 mapped-ram I/O, Intel WHPX suspend,
	// and vGPU snapshot replay) unless explicitly declared in Capabilities.
	for _, tc := range []struct {
		name string
		m    Manifest
		want bool
	}{
		{
			name: "partial-suspend-patches",
			m: Manifest{Patches: []Patch{
				{Name: "qemu-win32-mapped-ram-io.patch"},
				{Name: "qemu-intel-whpx-suspend.patch"},
			}},
			want: false,
		},
		{
			name: "all-suspend-patches",
			m: Manifest{Patches: []Patch{
				{Name: "qemu-win32-mapped-ram-io.patch"},
				{Name: "qemu-intel-whpx-suspend.patch"},
				{Name: "reims-vgpu-snapshot-replay.patch"},
			}},
			want: true,
		},
		{
			name: "explicit-vm-suspend-capability",
			m:    Manifest{Capabilities: []string{"vm-suspend"}},
			want: true,
		},
	} {
		if got := tc.m.HasCapability("vm-suspend"); got != tc.want {
			t.Fatalf("%s: HasCapability(vm-suspend) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMultiKindCoexistenceAndCompatibility(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{DataRoot: root, ActiveRuntime: "abc1234"}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}

	// Legacy layout: runtimes/abc1234/manifest.json
	legacyDir := filepath.Join(cfg.RuntimesDir(), "abc1234")
	_ = os.MkdirAll(legacyDir, 0o755)
	legacyM, _ := json.Marshal(Manifest{SchemaVersion: 2, Commit: "abc1234", BuiltAt: "2026-11-28T00:00:00Z"})
	_ = os.WriteFile(filepath.Join(legacyDir, "manifest.json"), legacyM, 0o644)

	// New kind layout: runtimes/qemu-ovmf/9.2.0/manifest.json
	ovmfDir := filepath.Join(cfg.RuntimesDir(), "qemu-ovmf", "9.2.0")
	_ = os.MkdirAll(ovmfDir, 0o755)
	ovmfM, _ := json.Marshal(Manifest{
		SchemaVersion: 2,
		Kind:          "qemu-ovmf",
		RuntimeAPI:    "2.0.0",
		Commit:        "9.2.0",
		BuiltAt:       "2026-11-29T00:00:00Z",
		Capabilities:  []string{"whpx", "virtio-gpu"},
	})
	_ = os.WriteFile(filepath.Join(ovmfDir, "manifest.json"), ovmfM, 0o644)

	list, err := List(cfg)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %d (err=%v), want 2", len(list), err)
	}
	reimsRT, err := ResolveForKind(cfg, DefaultKind)
	if err != nil || reimsRT.Commit != "abc1234" {
		t.Fatalf("ResolveForKind(reims-vgpu) = %+v, err=%v", reimsRT, err)
	}
	ovmfRT, err := ResolveForKind(cfg, "qemu-ovmf")
	if err != nil || ovmfRT.Commit != "9.2.0" {
		t.Fatalf("ResolveForKind(qemu-ovmf) = %+v, err=%v", ovmfRT, err)
	}

	// Compatibility checks.
	if err := CheckCompatibility("qemu-ovmf", "^2.0.0", *ovmfRT); err != nil {
		t.Fatalf("expected compatible, got %v", err)
	}
	if err := CheckCompatibility("qemu-ovmf", "^1.0.0", *ovmfRT); err == nil {
		t.Fatal("expected incompatible runtime_api error")
	}
	if err := CheckCompatibility("reims-vgpu", "^1.0.0", *ovmfRT); err == nil {
		t.Fatal("expected kind mismatch error")
	}

	// Third-party provenance guard.
	if err := ValidateThirdPartyProvenance(Manifest{Origin: "third-party", Channel: "stable", License: "GPL-2.0", SourcePackage: "src.tar.zst"}); err == nil {
		t.Fatal("third-party cannot enter stable channel")
	}
	if err := ValidateThirdPartyProvenance(Manifest{Origin: "third-party", Channel: "community", License: "GPL-2.0"}); err == nil {
		t.Fatal("third-party missing source_package should fail")
	}
	if err := ValidateThirdPartyProvenance(Manifest{Origin: "third-party", Channel: "community", License: "GPL-2.0", SourcePackage: "src.tar.zst"}); err != nil {
		t.Fatalf("valid third-party provenance rejected: %v", err)
	}
}
