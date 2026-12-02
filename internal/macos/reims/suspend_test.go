package reims

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestSuspendStateLifecycle(t *testing.T) {
	dir := t.TempDir()
	if HasSuspendState(dir) {
		t.Fatal("empty dir should not have suspend state")
	}

	// Only vmstate without meta -> incomplete.
	if err := os.WriteFile(SuspendStatePath(dir)+".tmp", []byte("vmstate-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if HasSuspendState(dir) {
		t.Fatal("vmstate without suspend.json should not count as complete suspend state")
	}

	active := rt.Installed{
		Commit: "3731afd-p9",
		Manifest: rt.Manifest{
			VendorQemuCommit: "4571bc5fecb039e8cfd6837e077810fbe074e11b",
		},
	}
	detail := VMDetail{
		Name:           "tahoe",
		Directory:      dir,
		CPUs:           8,
		Memory:         "8G",
		Graphics:       "reims-vgpu",
		Displays:       1,
		Resolution:     "1920x1080",
		DiskController: "nvme",
		Audio:          true,
		Network:        true,
		ExtraArgs:      "-machine kernel-irqchip=on -incoming defer",
	}
	media := filepath.Join(dir, "disk.qcow2")
	for _, path := range []string{media, filepath.Join(dir, "vm.toml")} {
		if err := os.WriteFile(path, []byte("state"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SealSuspend(detail, active, []string{media}); err != nil {
		t.Fatalf("SealSuspend: %v", err)
	}
	if !HasSuspendState(dir) {
		t.Fatal("expected HasSuspendState=true after writing both files")
	}

	got, err := ReadSuspendInfo(dir)
	if err != nil {
		t.Fatalf("ReadSuspendInfo: %v", err)
	}
	if got.VMStateSize != 13 || got.CPUs != 8 || got.ExtraArgs != "-machine kernel-irqchip=on" {
		t.Fatalf("unexpected suspend info: %+v", got)
	}

	// Compatible check passes.
	if diffs := ValidateSuspendCompatibility(*got, detail, active); len(diffs) != 0 {
		t.Fatalf("expected compatible, got %v", diffs)
	}

	// Hardware and runtime mismatch checks trigger.
	changedDetail := detail
	changedDetail.CPUs = 12
	changedDetail.Memory = "16G"
	changedRT := active
	changedRT.Manifest.VendorQemuCommit = "deadbeef00000000000000000000000000000000"
	diffs := ValidateSuspendCompatibility(*got, changedDetail, changedRT)
	if len(diffs) != 3 {
		t.Fatalf("expected 3 diffs, got %v", diffs)
	}

	if err := RemoveSuspendState(dir); err != nil {
		t.Fatalf("RemoveSuspendState: %v", err)
	}
	if HasSuspendState(dir) {
		t.Fatal("expected HasSuspendState=false after RemoveSuspendState")
	}
}

func TestIncomingDeferArgsIdempotent(t *testing.T) {
	if HasIncomingDeferArg("") || HasIncomingDeferArg("-machine q35") {
		t.Fatal("unexpected HasIncomingDeferArg=true")
	}
	m := MergeIncomingDeferArgs(`-drive "id=x,file=C:/a b/c.img"`)
	if !HasIncomingDeferArg(m) {
		t.Fatalf("expected -incoming defer in %q", m)
	}
	if m2 := MergeIncomingDeferArgs(m); m2 != m {
		t.Fatalf("MergeIncomingDeferArgs not idempotent: %q vs %q", m2, m)
	}
	if s := StripIncomingDeferArgs(m + " -incoming=defer"); s != `-drive "id=x,file=C:/a b/c.img"` {
		t.Fatalf("StripIncomingDeferArgs = %q", s)
	}
}

func TestSuspendLegacyRuntimeStillRequiresExactVersion(t *testing.T) {
	qemu := strings.Repeat("a", 40)
	state := SuspendInfo{RuntimeCommit: "a1b2c3d", VendorQemuCommit: qemu}
	active := rt.Installed{Commit: "a1b2c3d", Manifest: rt.Manifest{VendorQemuCommit: qemu}}
	if diffs := ValidateSuspendCompatibility(state, VMDetail{}, active); len(diffs) != 0 {
		t.Fatalf("legacy exact version rejected: %v", diffs)
	}
	active.Commit = "a1b2c3d-p1"
	active.Manifest.SuspendCompatID = "a1b2c3d"
	if diffs := ValidateSuspendCompatibility(state, VMDetail{}, active); len(diffs) != 1 || !strings.Contains(diffs[0], "Runtime") {
		t.Fatalf("legacy state accepted a different revision: %v", diffs)
	}

	state.SuspendCompatID = "a1b2c3d"
	active.Manifest.SuspendCompatID = "d4e5f6a"
	if diffs := ValidateSuspendCompatibility(state, VMDetail{}, active); len(diffs) == 0 {
		t.Fatal("compatibility declaration for another family was accepted")
	}
}

func TestValidateSetRejectsSuspendedVM(t *testing.T) {
	issues := ValidateSetLocalized(
		SetOpts{Name: "tahoe", CPUs: 6},
		VMDetail{Name: "tahoe", State: "suspended", CPUs: 8, Memory: "8G"},
		host.Report{LogicalCPUs: 16, TotalRAMGB: 32},
		i18n.EnUS,
	)
	if len(issues) == 0 || issues[0].Code != "vm_suspended" {
		t.Fatalf("expected vm_suspended validation issue, got %+v", issues)
	}
	if !strings.Contains(strings.ToLower(issues[0].Message), "suspend") {
		t.Fatalf("unexpected message: %q", issues[0].Message)
	}
}
