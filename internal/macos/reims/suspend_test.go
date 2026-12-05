package reims

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestCleanStaleSuspendArtifacts(t *testing.T) {
	const state, meta = SuspendStateFileName, SuspendMetaFileName
	const stateTmp, metaTmp = state + ".tmp", meta + ".tmp"
	for _, tt := range []struct {
		name    string
		files   []string
		removed []string
		present bool
	}{
		{name: "empty"},
		{name: "staged state only", files: []string{stateTmp}, removed: []string{stateTmp}},
		{name: "state only", files: []string{state}, removed: []string{state}},
		{name: "metadata without state", files: []string{meta, metaTmp}, removed: []string{metaTmp, meta}},
		{name: "published pair", files: []string{state, meta, stateTmp, metaTmp}, present: true},
		{name: "published state with staged metadata", files: []string{state, metaTmp, stateTmp}, present: true},
		{name: "staged pair", files: []string{stateTmp, metaTmp}, present: true},
		{name: "staged pair with orphaned published metadata", files: []string{stateTmp, metaTmp, meta}, present: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if present, err := InspectSuspendState(dir); err != nil || present != tt.present {
				t.Fatalf("inspect = %t, %v, want present = %t", present, err, tt.present)
			}
			removed, err := CleanStaleSuspendArtifacts(dir)
			var wantErr error
			if tt.present {
				wantErr = ErrSuspendStatePresent
			}
			var want []string
			for _, name := range tt.removed {
				want = append(want, filepath.Join(dir, name))
			}
			if !errors.Is(err, wantErr) || !slices.Equal(removed, want) {
				t.Fatalf("removed = %v, %v, want %v, %v", removed, err, want, wantErr)
			}
			for _, name := range tt.files {
				path := filepath.Join(dir, name)
				if slices.Contains(want, path) {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("removed %s still present or inaccessible: %v", name, err)
					}
					continue
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
					t.Fatalf("preserved %s = %q, %v", name, data, err)
				}
			}
		})
	}
}

func TestCleanStaleSuspendArtifactsBlankDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path := SuspendStatePath(dir) + ".tmp"
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, blank := range []string{"", " \t"} {
		if removed, err := CleanStaleSuspendArtifacts(blank); removed != nil || err != nil {
			t.Fatalf("clean blank path %q = %v, %v", blank, removed, err)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestCleanStaleSuspendArtifactsPreservesFilesWhenPathIsDirectory(t *testing.T) {
	dir := t.TempDir()
	staged := SuspendStatePath(dir) + ".tmp"
	if err := os.WriteFile(staged, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := SuspendMetaPath(dir) + ".tmp"
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	removed, err := CleanStaleSuspendArtifacts(dir)
	if !errors.Is(err, ErrSuspendArtifactsUncertain) || !strings.Contains(err.Error(), "is a directory: "+blocked) || len(removed) != 0 {
		t.Fatalf("clean with blocked metadata = %v, %v", removed, err)
	}
	if st, err := os.Stat(blocked); err != nil || !st.IsDir() {
		t.Fatalf("expected directory to remain: %v, %v", st, err)
	}
	if data, err := os.ReadFile(staged); err != nil || string(data) != "data" {
		t.Fatalf("staged state = %q, %v", data, err)
	}
}

func TestCleanStaleSuspendArtifactsPreservesPairWhenStatFails(t *testing.T) {
	dir := t.TempDir()
	state := SuspendStatePath(dir) + ".tmp"
	meta := SuspendMetaPath(dir) + ".tmp"
	for _, path := range []string{state, meta} {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := cleanStaleSuspendArtifacts(dir, func(path string) (os.FileInfo, error) {
		if path == meta {
			return nil, &os.PathError{Op: "lstat", Path: path, Err: os.ErrPermission}
		}
		return os.Lstat(path)
	}, os.Stat)
	if !errors.Is(err, ErrSuspendArtifactsUncertain) || !errors.Is(err, os.ErrPermission) || len(removed) != 0 {
		t.Fatalf("cleanup = %v, %v, want permission error without removals", removed, err)
	}
	for _, path := range []string{state, meta} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
			t.Fatalf("%s = %q, %v", path, data, err)
		}
	}
}

type suspendSymlinkInfo struct{ os.FileInfo }

func (st suspendSymlinkInfo) Mode() os.FileMode { return st.FileInfo.Mode() | os.ModeSymlink }

func TestCleanStaleSuspendArtifactsSymlinkTargets(t *testing.T) {
	for _, tt := range []struct {
		name    string
		statErr error
		wantErr error
	}{
		{name: "valid target", wantErr: ErrSuspendStatePresent},
		{name: "target inaccessible", statErr: os.ErrPermission, wantErr: ErrSuspendArtifactsUncertain},
		{name: "dangling link", statErr: os.ErrNotExist},
		{name: "directory target", wantErr: ErrSuspendArtifactsUncertain},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			state, meta := SuspendStatePath(dir), SuspendMetaPath(dir)
			for _, path := range []string{state, meta} {
				if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			target := filepath.Join(t.TempDir(), "target")
			if tt.name == "directory target" {
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(target, []byte("snapshot"), 0o600); err != nil {
				t.Fatal(err)
			}
			removed, err := cleanStaleSuspendArtifacts(dir, func(path string) (os.FileInfo, error) {
				st, err := os.Lstat(path)
				if err == nil && path == state {
					return suspendSymlinkInfo{st}, nil
				}
				return st, err
			}, func(path string) (os.FileInfo, error) {
				if path != state {
					t.Fatalf("unexpected symlink lookup: %s", path)
				}
				if tt.statErr != nil {
					return nil, &os.PathError{Op: "stat", Path: path, Err: tt.statErr}
				}
				return os.Stat(target)
			})
			if !errors.Is(err, tt.wantErr) || tt.statErr == os.ErrPermission && !errors.Is(err, tt.statErr) {
				t.Fatalf("cleanup = %v, %v, want %v", removed, err, tt.wantErr)
			}
			if tt.wantErr == nil {
				if !slices.Equal(removed, []string{state, meta}) {
					t.Fatalf("removed = %v, want state and metadata", removed)
				}
				for _, path := range []string{state, meta} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Fatalf("removed artifact %s still present or inaccessible: %v", path, err)
					}
				}
				if data, err := os.ReadFile(target); err != nil || string(data) != "snapshot" {
					t.Fatalf("target = %q, %v", data, err)
				}
				return
			}
			if len(removed) != 0 {
				t.Fatalf("removed = %v, want no removals", removed)
			}
			for _, path := range []string{state, meta} {
				if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
					t.Fatalf("%s = %q, %v", path, data, err)
				}
			}
		})
	}
}

func TestSuspendStateWithSymlink(t *testing.T) {
	dir := t.TempDir()
	state := SuspendStatePath(dir)
	target := filepath.Join(t.TempDir(), "snapshot")
	media := filepath.Join(dir, "disk.qcow2")
	for _, path := range []string{state + ".tmp", media, filepath.Join(dir, "vm.toml")} {
		if err := os.WriteFile(path, []byte("state"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	detail := VMDetail{Name: "mac", Directory: dir}
	active := rt.Installed{}
	if _, err := SealSuspend(detail, active, []string{media}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("state"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, state); err != nil {
		const errorPrivilegeNotHeld = syscall.Errno(1314)
		if errors.Is(err, os.ErrPermission) || errors.Is(err, errorPrivilegeNotHeld) {
			t.Skipf("cannot create a real symlink: %v", err)
		}
		t.Fatal(err)
	}
	if !HasSuspendState(dir) {
		t.Fatal("linked snapshot was not recognized")
	}
	if present, err := InspectSuspendState(dir); err != nil || !present {
		t.Fatalf("inspect = %t, %v, want snapshot", present, err)
	}
	if info, err := ReadSuspendInfo(dir); err != nil || info.VMStateSize != 5 {
		t.Fatalf("read = %+v, %v, want linked snapshot size", info, err)
	}
	if path, paths, err := ValidateSuspendFiles(detail, active); err != nil || path != state || !slices.Equal(paths, []string{media}) {
		t.Fatalf("validate = %q, %v, %v", path, paths, err)
	}
	if removed, err := CleanStaleSuspendArtifacts(dir); !errors.Is(err, ErrSuspendStatePresent) || len(removed) != 0 {
		t.Fatalf("cleanup = %v, %v, want snapshot preserved", removed, err)
	}
	if got, err := os.Readlink(state); err != nil || got != target {
		t.Fatalf("link = %q, %v, want %q", got, err, target)
	}
	if _, _, err := ValidateSuspendFiles(detail, active); err != nil {
		t.Fatalf("snapshot after cleanup: %v", err)
	}
}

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
	m := MergeIncomingDeferArgs(`-drive "id=x,file=C:/a b/c.img"`)
	if !strings.HasSuffix(m, " -incoming defer") {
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
	issues := ValidateSet(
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
