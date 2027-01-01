package datamigrate

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

type fakeRebase struct {
	calls  []fyrun.ImgRebaseOptions
	ignore bool
}

func (*fakeRebase) Info(context.Context, string) (fyrun.ImageInfo, error) {
	return fyrun.ImageInfo{Format: "qcow2"}, nil
}

func (f *fakeRebase) Rebase(_ context.Context, opts fyrun.ImgRebaseOptions) error {
	f.calls = append(f.calls, opts)
	if f.ignore {
		return nil
	}
	return writeBackingHeader(opts.Path, opts.Backing)
}

func writeBackingHeader(file, backing string) error {
	raw := make([]byte, 104)
	copy(raw, "QFI\xfb")
	binary.BigEndian.PutUint32(raw[4:], 3)
	if backing != "" {
		binary.BigEndian.PutUint64(raw[8:], uint64(len(raw)))
		binary.BigEndian.PutUint32(raw[16:], uint32(len(backing)))
	}
	return os.WriteFile(file, append(raw, backing...), 0600)
}

func TestFyRunRebaseOnlyVerifiedCopies(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	move := func(path string) string { return filepath.Join(target, filepath.Base(path)) }
	old := filepath.Join(source, "disk.qcow2")
	base := filepath.Join(source, "base.qcow2")
	for _, dir := range []string{source, target} {
		if err := writeBackingHeader(filepath.Join(dir, "disk.qcow2"), base); err != nil {
			t.Fatal(err)
		}
		if err := writeBackingHeader(filepath.Join(dir, "base.qcow2"), ""); err != nil {
			t.Fatal(err)
		}
	}
	img := &fakeRebase{}
	run := func(dst string) error { return rebaseFyRunChain(t.Context(), img, target, old, dst, move) }
	if err := run(old); err == nil || len(img.calls) != 0 {
		t.Fatal("source write permitted")
	}
	img.ignore = true
	if err := run(move(old)); err == nil {
		t.Fatal("accepted successful exit without header update")
	}
	img.ignore = false
	if err := run(move(old)); err != nil {
		t.Fatal(err)
	}
	if err := run(move(old)); err != nil || len(img.calls) != 2 {
		t.Fatalf("retry: %v, calls %v", err, img.calls)
	}
	if img.calls[1] != (fyrun.ImgRebaseOptions{Path: move(old), Backing: move(base), BackingFormat: "qcow2"}) {
		t.Fatal(img.calls)
	}
	if original, ok, err := host.ReadQCOW2BackingPath(old); err != nil || !ok || original != base {
		t.Fatalf("source backing = %q, %v", original, err)
	}
}

func TestFyRunCopiedRegistryNeedsNoLegacyTool(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	source := t.TempDir()
	target := &config.Config{DataRoot: t.TempDir()}
	store := registry.Store{Dir: registry.Dir(target.DataRoot)}
	src := mkVM(t, source, "mac", nil)
	dst := mkVM(t, target.DataRoot, "mac", nil)
	parent := filepath.Join(src, "parent.qcow2")
	move := func(path string) string {
		if rel, ok := config.RelativeDataPath(source, path); ok {
			return filepath.Join(target.DataRoot, rel)
		}
		return path
	}
	if err := store.RegisterVM(t.Context(), "mac", src); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{src, dst} {
		if err := writeBackingHeader(filepath.Join(dir, "parent.qcow2"), ""); err != nil {
			t.Fatal(err)
		}
		if err := writeBackingHeader(filepath.Join(dir, "disk.qcow2"), parent); err != nil {
			t.Fatal(err)
		}
	}
	cfg := registry.VMConfig{
		"name": "mac", "profile": "q35-x86_64", "cpus": 4, "memory_mib": 8192,
		"disk": filepath.Join(src, "disk.qcow2"),
		"q35": map[string]any{
			"disk_controller": "nvme", "opencore": filepath.Join(src, "efi.img"),
			"firmware_code": "OVMF_CODE.fd", "firmware_vars": "OVMF_VARS.fd",
		},
	}
	if err := store.CreateVMConfig(t.Context(), dst, cfg); err != nil {
		t.Fatal(err)
	}
	img := &fakeRebase{}
	record := filepath.Join(dst, "fyrun.state.json")
	if err := os.WriteFile(record, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareFyRunCopies(t.Context(), source, target, img, move); err == nil || len(img.calls) != 0 {
		t.Fatalf("rebase allowed despite unreadable runtime state: %v", err)
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	if err := prepareFyRunCopies(t.Context(), source, target, img, move); err != nil {
		t.Fatal(err)
	}
	if err := reims.PrepareRelocatedVMs(t.Context(), source, target, move); err != nil {
		t.Fatal(err)
	}
	got, err := registry.ReadVMConfig(dst)
	if err != nil || got["disk"] != filepath.Join(dst, "disk.qcow2") || got.Table("q35")["opencore"] != filepath.Join(dst, "efi.img") {
		t.Fatalf("relocated config = %#v, err = %v", got, err)
	}
	if len(img.calls) != 1 || img.calls[0].Path != got["disk"] || img.calls[0].Backing != move(parent) {
		t.Fatalf("unexpected operations: %+v", img.calls)
	}
}

func TestPrepareFyRunCopiesPrechecksAllVMsBeforeMutatingAny(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	source := t.TempDir()
	target := &config.Config{DataRoot: t.TempDir()}
	store := registry.Store{Dir: registry.Dir(target.DataRoot)}
	move := func(path string) string {
		if rel, ok := config.RelativeDataPath(source, path); ok {
			return filepath.Join(target.DataRoot, rel)
		}
		return path
	}

	// Register VM1 (stopped, has backing chain + absolute disk path) before VM2 (suspended).
	src1, dst1 := mkVM(t, source, "vm1", nil), mkVM(t, target.DataRoot, "vm1", nil)
	src2, dst2 := mkVM(t, source, "vm2", nil), mkVM(t, target.DataRoot, "vm2", nil)
	parent := filepath.Join(src1, "parent.qcow2")
	for _, dir := range []string{src1, dst1} {
		if err := writeBackingHeader(filepath.Join(dir, "parent.qcow2"), ""); err != nil {
			t.Fatal(err)
		}
		if err := writeBackingHeader(filepath.Join(dir, "disk.qcow2"), parent); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range []struct {
		name, src, dst string
	}{
		{"vm1", src1, dst1},
		{"vm2", src2, dst2},
	} {
		if err := store.RegisterVM(t.Context(), item.name, item.src); err != nil {
			t.Fatal(err)
		}
		cfg := registry.VMConfig{
			"name": item.name, "profile": "q35-x86_64", "cpus": 4, "memory_mib": 8192,
			"disk": filepath.Join(item.src, "disk.qcow2"),
			"q35": map[string]any{
				"disk_controller": "nvme", "opencore": "opencore.qcow2",
				"firmware_code": "OVMF_CODE.fd", "firmware_vars": "OVMF_VARS.fd",
			},
		}
		if err := store.CreateVMConfig(t.Context(), item.dst, cfg); err != nil {
			t.Fatal(err)
		}
	}
	// Put VM2 in suspended state (partial suspend marker).
	if err := os.WriteFile(filepath.Join(dst2, "fyrun.vmstate"), []byte("snap"), 0o600); err != nil {
		t.Fatal(err)
	}

	img := &fakeRebase{}
	if err := prepareFyRunCopies(t.Context(), source, target, img, move); err == nil {
		t.Fatal("expected error when second VM has FyRun suspend state")
	}
	if len(img.calls) != 0 {
		t.Fatalf("earlier VM was rebased before failing precheck on later VM: %+v", img.calls)
	}
	got1, err := registry.ReadVMConfig(dst1)
	if err != nil {
		t.Fatal(err)
	}
	if got1["disk"] != filepath.Join(src1, "disk.qcow2") {
		t.Fatalf("earlier VM vm.toml was mutated despite later VM failing precheck: %#v", got1["disk"])
	}
}

func TestCollectFyRunCopiesBlocksSuspendedVMWithoutRuntime(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	source := t.TempDir()
	target := &config.Config{DataRoot: t.TempDir()}
	store := registry.Store{Dir: registry.Dir(target.DataRoot)}
	src, dst := mkVM(t, source, "mac", nil), mkVM(t, target.DataRoot, "mac", nil)
	if err := store.RegisterVM(t.Context(), "mac", src); err != nil {
		t.Fatal(err)
	}
	cfg := registry.VMConfig{
		"name": "mac", "profile": "q35-x86_64", "cpus": 4, "memory_mib": 8192,
		"disk": "disk.qcow2",
		"q35": map[string]any{
			"disk_controller": "nvme", "opencore": "opencore.qcow2",
			"firmware_code": "OVMF_CODE.fd", "firmware_vars": "OVMF_VARS.fd",
		},
	}
	if err := store.CreateVMConfig(t.Context(), dst, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "fyrun.state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	move := func(path string) string {
		if rel, ok := config.RelativeDataPath(source, path); ok {
			return filepath.Join(target.DataRoot, rel)
		}
		return path
	}
	if _, err := collectFyRunCopies(target, move); err == nil {
		t.Fatal("expected collectFyRunCopies to reject unreadable fyrun.state.json even without FyRun runtime")
	}
}
