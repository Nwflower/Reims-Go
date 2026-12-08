package reims

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/pelletier/go-toml/v2"
)

func testRelocatePath(source, target string) func(string) string {
	return func(path string) string {
		if rel, ok := config.RelativeDataPath(source, path); ok {
			return filepath.Join(target, rel)
		}
		return path
	}
}

func TestRelocateBackingChainPreservesSourceAndExternalImages(t *testing.T) {
	base := t.TempDir()
	source, target := filepath.Join(base, "old"), filepath.Join(base, "new")
	cfg := &config.Config{DataRoot: target}
	move := testRelocatePath(source, target)
	for _, root := range []string{source, target} {
		writeTestCoWFile(t, filepath.Join(root, "base.raw"), make([]byte, 128))
		writeTestCoWFile(t, filepath.Join(root, "overlay"), testBackingHeader("base.raw"))
	}
	if err := RelocateBackingChain(t.Context(), cfg, filepath.Join(source, "overlay"), filepath.Join(target, "overlay"), move); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(base, "external", "overlay")
	header := testBackingHeader(filepath.Join(source, "base.raw"))
	writeTestCoWFile(t, external, header)
	if err := RelocateBackingChain(t.Context(), cfg, external, external, move); err == nil {
		t.Fatal("expected external image to prevent cleanup of its backing file")
	}
	raw, err := os.ReadFile(external)
	if err != nil || !bytes.Equal(header, raw) {
		t.Fatalf("external overlay changed: %v", err)
	}
}

func TestRelocateVMSettingsNeedsSupportedRuntimeSetter(t *testing.T) {
	base := t.TempDir()
	source, target := filepath.Join(base, "old"), filepath.Join(base, "new")
	path := filepath.Join(source, "images", "file")
	for _, field := range []string{"disk", "q35.opencore", "q35.firmware_code", "q35.firmware_vars", "vmapple.aux"} {
		t.Run(field, func(t *testing.T) {
			writeTestCoWFile(t, filepath.Join(target, "vm", "vm.toml"), []byte(fmt.Sprintf("%s = %q\n", field, path)))
			tools := relocationTools{cfg: &config.Config{DataRoot: target}}
			err := tools.prepareVM(t.Context(), "vm", filepath.Join(source, "vm"), filepath.Join(target, "vm"), true, testRelocatePath(source, target))
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("expected blocked relocation for %s, got %v", field, err)
			}
		})
	}
}

func TestRelocateDeferredVMsPreservesRuntimeVersion(t *testing.T) {
	root := t.TempDir()
	source, target := filepath.Join(root, "old"), filepath.Join(root, "copy")
	oldVM, external := filepath.Join(source, "vm"), filepath.Join(root, "external")
	path := filepath.Join(target, "config", "migrations.toml")
	writeTestCoWFile(t, path, []byte(fmt.Sprintf("done=4\nnext=9\ndeferred=[%q,%q]\n", oldVM, external)))
	if err := relocateDeferredVMs(path, testRelocatePath(source, target)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	var state struct {
		Done, Next int
		Deferred   []string
	}
	if err != nil || toml.Unmarshal(raw, &state) != nil || state.Done != 4 || state.Next != 9 ||
		!reflect.DeepEqual(state.Deferred, []string{filepath.Join(target, "vm"), external}) {
		t.Fatalf("state=%s, err=%v", raw, err)
	}
}

func TestRelocateArgumentsPreservesQEMUEscapesAndBoundaries(t *testing.T) {
	base := t.TempDir()
	source, target := filepath.Join(base, "old"), filepath.Join(base, "new folder")
	move := testRelocatePath(source, target)
	old := filepath.ToSlash(filepath.Join(source, "disk,,one.img"))
	next := filepath.ToSlash(filepath.Join(target, "disk,,one.img"))
	socket := filepath.Join(source, "qmp.sock")
	external := filepath.Join(source+"-copy", "disk")
	vm := relocatedVMConfig{
		ExtraArgs: []string{"-drive", "file=" + old + ",format=raw", "-qmp", "unix:" + filepath.ToSlash(socket) + ",server=on", external},
		ExtraEnv:  map[string]string{"OUTSIDE": external, "SOCKET": socket},
	}
	opts := vm.relocatedOptions("test", move)
	want := []string{"-drive", "file=" + next + ",format=raw", "-qmp", "unix:" + filepath.ToSlash(move(socket)) + ",server=on", external}
	args, err := ShellArgs(*opts.ExtraArgs)
	if err != nil || !reflect.DeepEqual(args, want) || !reflect.DeepEqual(opts.Env, []string{"SOCKET=" + move(socket)}) {
		t.Fatalf("args=%q env=%q, err=%v", args, opts.Env, err)
	}
}

func TestPrepareRelocatedVMsWithRealRuntime(t *testing.T) {
	img, ctl := os.Getenv("REIMS_GO_TEST_QEMU_IMG"), os.Getenv("REIMS_GO_TEST_CTL")
	if img == "" || ctl == "" {
		t.Skip("set REIMS_GO_TEST_QEMU_IMG and REIMS_GO_TEST_CTL to verify migration with a portable runtime")
	}
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	base := t.TempDir()
	source, target := filepath.Join(base, "old"), filepath.Join(base, "new folder")
	oldVM, newVM := filepath.Join(source, "vm"), filepath.Join(target, "vm")
	baseFile, mid, leaf := filepath.Join(oldVM, "base.raw"), filepath.Join(oldVM, "middle.qcow2"), filepath.Join(oldVM, "disk.qcow2")
	writeTestCoWFile(t, baseFile, bytes.Repeat([]byte{1, 2, 3, 4}, 1<<18))
	command := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), img, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("qemu-img %s: %v (%s)", args[0], err, out)
		}
		return out
	}
	command("create", "-f", "qcow2", "-F", "raw", "-b", baseFile, mid)
	command("create", "-f", "qcow2", "-F", "qcow2", "-b", mid, leaf)
	command("snapshot", "-c", "before-move", leaf)
	oldMedia := filepath.Join(oldVM, "installer.img.raw")
	writeTestCoWFile(t, oldMedia, make([]byte, 4096))
	body := fmt.Sprintf("name='vm'\nprofile='q35-x86_64'\ncpus=2\nmemory_mib=2048\ndisk='disk.qcow2'\nextra_args=['-drive',%q]\n[extra_env]\nREIMS_TEST_FILE=%q\n[q35]\nopencore='oc.img'\nfirmware_code='code.fd'\nfirmware_vars='vars.fd'\ninstaller=%q\n", "file="+filepath.ToSlash(oldMedia), oldMedia, oldMedia)
	writeTestCoWFile(t, filepath.Join(oldVM, "vm.toml"), []byte(body))
	if err := os.CopyFS(target, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{DataRoot: target}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	tools := relocationTools{cfg: cfg, reims: &rt.Installed{Dir: filepath.Dir(filepath.Dir(ctl))}}
	if !samePathString(tools.reims.QemuImgPath(), img) {
		t.Fatal("select qemu-img and reims-ctl from the same portable runtime")
	}
	writeTestRegistry(t, target, []registeredVMEntry{{Name: "vm", Dir: oldVM}})
	if err := tools.prepareVMs(t.Context(), source, testRelocatePath(source, target)); err != nil {
		t.Fatal(err)
	}
	var vm relocatedVMConfig
	raw, err := os.ReadFile(filepath.Join(newVM, "vm.toml"))
	if err != nil || toml.Unmarshal(raw, &vm) != nil {
		t.Fatalf("read migrated VM: %v", err)
	}
	nextMedia := filepath.Join(newVM, filepath.Base(oldMedia))
	if !samePathString(vm.Q35.Installer, nextMedia) || vm.ExtraEnv["REIMS_TEST_FILE"] != nextMedia ||
		!reflect.DeepEqual(vm.ExtraArgs, []string{"-drive", "file=" + filepath.ToSlash(nextMedia)}) {
		t.Fatalf("runtime settings = %+v", vm)
	}
	raw, err = os.ReadFile(filepath.Join(oldVM, "vm.toml"))
	if err != nil || string(raw) != body {
		t.Fatalf("source VM changed: %v", err)
	}
	newDisk := filepath.Join(newVM, "disk.qcow2")
	command("compare", leaf, newDisk)
	if err := os.Rename(source, source+"-offline"); err != nil {
		t.Fatal(err)
	}
	command("check", newDisk)
	if list := command("snapshot", "-l", newDisk); !bytes.Contains(list, []byte("before-move")) {
		t.Fatalf("snapshot missing: %s", list)
	}
	command("snapshot", "-a", "before-move", newDisk)
	command("compare", newDisk, filepath.Join(newVM, "base.raw"))
}
