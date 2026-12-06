package host

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func TestRuntimeQEMUPathForBundledCompatibilityMode(t *testing.T) {
	root := filepath.Join(t.TempDir(), "runtimes")
	for _, entry := range []struct {
		path string
		want bool
	}{
		{`abc1234\compat\wire2\qemu\bin\qemu-system-x86_64.exe`, true},
		{`abc1234-p2\compat\wire2\qemu\bin\qemu-system-x86_64.exe`, true},
		{`abc1234\qemu\bin\qemu-system-x86_64.exe`, true},
		{`stambha-hosted\v1\qemu\bin\qemu-system-x86_64.exe`, true},
		{`abc1234\compat\other\qemu\bin\qemu-system-x86_64.exe`, false},
		{`abc1234\extra\wire2\qemu\bin\qemu-system-x86_64.exe`, false},
		{`other\compat\wire2\qemu\bin\qemu-system-x86_64.exe`, false},
		{`abc1234-p0\compat\wire2\qemu\bin\qemu-system-x86_64.exe`, false},
		{`abc1234\compat\wire2\qemu\bin\other.exe`, false},
		{`abc1234\compat\wire2\nested\qemu\bin\qemu-system-x86_64.exe`, false},
		{`..\abc1234\compat\wire2\qemu\bin\qemu-system-x86_64.exe`, false},
	} {
		if got := runtimeQEMUPath(root, filepath.Join(root, entry.path)); got != entry.want {
			t.Errorf("runtimeQEMUPath(%q) = %v, want %v", entry.path, got, entry.want)
		}
	}
}

func TestReadASLRFilterAfterEnumeration(t *testing.T) {
	hive := registry.CURRENT_USER
	keyPath := fmt.Sprintf(`Software\Reims-Go-ASLR-Test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	image, _, err := registry.CreateKey(hive, keyPath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.DeleteKey(hive, keyPath)
	defer image.Close()
	child, _, err := registry.CreateKey(image, "filter", registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	defer registry.DeleteKey(image, "filter")
	names, err := image.ReadSubKeyNames(-1)
	if err != nil || len(names) != 1 {
		t.Fatalf("enumerated %v: %v", names, err)
	}
	name := names[0]
	if _, owned, err := readASLRFilter(image, name); err != nil || owned {
		t.Fatalf("existing subkey without FilterFullPath: owned %v, err %v", owned, err)
	}
	if err := child.SetDWordValue("FilterFullPath", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readASLRFilter(image, name); err == nil || aslrKeyGone(err) {
		t.Fatalf("invalid path value reported as a deleted key: %v", err)
	}
	if err := registry.DeleteKey(image, name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readASLRFilter(image, name); !aslrKeyGone(err) {
		t.Fatalf("reading a filter removed since enumeration: %v", err)
	}
	if aslrKeyGone(windows.ERROR_ACCESS_DENIED) || !aslrKeyGone(windows.ERROR_KEY_DELETED) {
		t.Fatal("only disappearance should be ignored; access denied must reach UAC")
	}
}

func TestQEMUASLRFollowsRuntimeAndRestoresOnlyOwnedRules(t *testing.T) {
	imagePath := fmt.Sprintf(`Software\Reims-Go-ASLR-Test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	hive := registry.CURRENT_USER
	image, _, err := registry.CreateKey(hive, imagePath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		names, _ := image.ReadSubKeyNames(-1)
		for _, name := range names {
			if err := registry.DeleteKey(image, name); err != nil {
				t.Error(err)
			}
		}
		image.Close()
		if err := registry.DeleteKey(hive, imagePath); err != nil {
			t.Error(err)
		}
	}()
	root := filepath.Join(t.TempDir(), "runtimes")
	current := filepath.Join(root, "current", "qemu", "bin", qemuImage)
	backup := filepath.Join(root, "backup", "qemu", "bin", qemuImage)
	update := func(target string) {
		t.Helper()
		if err := reconcileQEMUASLR(hive, imagePath, root, target, true); err != nil {
			t.Fatal(err)
		}
	}
	countFilters := func(want int) {
		t.Helper()
		names, err := image.ReadSubKeyNames(-1)
		if err != nil || len(names) != want {
			t.Fatalf("filters = %v, want %d, err = %v", names, want, err)
		}
	}
	update("")
	countFilters(0)
	update(current)
	update(current)
	countFilters(1)
	readByte := func(k registry.Key, want byte) {
		t.Helper()
		b, _, err := k.GetBinaryValue("MitigationOptions")
		if err != nil || len(b) != 24 || b[2] != want {
			t.Fatalf("mitigations = %x, want byte 2 = %02x, err = %v", b, want, err)
		}
	}
	names, _ := image.ReadSubKeyNames(-1)
	active, err := registry.OpenKey(image, names[0], registry.READ)
	if err != nil {
		t.Fatal(err)
	}
	readByte(active, 0x11)
	active.Close()
	probe := func(target string, want error) {
		t.Helper()
		if err := reconcileQEMUASLR(hive, imagePath, root, target, false); !errors.Is(err, want) {
			t.Fatalf("read-only check for %q: got %v, want %v", target, err, want)
		}
	}
	probe(current, nil)
	probe("", windows.ERROR_ACCESS_DENIED)
	countFilters(1)

	// One manual OFF override and unrelated bits on the backup runtime.
	manual, _, err := registry.CreateKey(image, "User filter", registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer manual.Close()
	if err := manual.SetStringValue("FilterFullPath", backup); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 24)
	b[2] = 0x82
	if err := manual.SetBinaryValue("MitigationOptions", b); err != nil {
		t.Fatal(err)
	}
	probe(backup, windows.ERROR_ACCESS_DENIED)
	countFilters(2)
	readByte(manual, 0x82)
	update(backup)
	countFilters(1)
	readByte(manual, 0x91)
	update(current)
	countFilters(2)
	readByte(manual, 0x82)
	update("")
	update("")
	countFilters(1)
	if _, _, err := manual.GetIntegerValue(aslrOriginal); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("ownership marker remains: %v", err)
	}

	// Options already ON before enabling continue to belong to the user.
	b[2] = 0x91
	if err := manual.SetBinaryValue("MitigationOptions", b); err != nil {
		t.Fatal(err)
	}
	update(backup)
	update("")
	readByte(manual, 0x91)
}

func TestQEMUASLRRestoresImageKey(t *testing.T) {
	imagePath := fmt.Sprintf(`Software\Reims-Go-ASLR-Test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	root := filepath.Join(t.TempDir(), "runtimes")
	target := filepath.Join(root, "current", "qemu", "bin", qemuImage)
	hive := registry.CURRENT_USER
	update := func(target string) error { return reconcileQEMUASLR(hive, imagePath, root, target, true) }
	t.Cleanup(func() {
		if err := update(""); err != nil {
			t.Error(err)
		}
		if err := registry.DeleteKey(hive, imagePath); err != nil && !errors.Is(err, registry.ErrNotExist) {
			t.Error(err)
		}
	})
	if err := reconcileQEMUASLR(hive, imagePath, root, target, false); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("missing image must require elevation: %v", err)
	}
	if k, err := registry.OpenKey(hive, imagePath, registry.READ); !errors.Is(err, registry.ErrNotExist) {
		k.Close()
		t.Fatalf("read-only check created the image key: %v", err)
	}
	if err := update(target); err != nil {
		t.Fatal(err)
	}
	if err := update(""); err != nil {
		t.Fatal(err)
	}
	if k, err := registry.OpenKey(hive, imagePath, registry.READ); !errors.Is(err, registry.ErrNotExist) {
		k.Close()
		t.Fatalf("new image key not removed: %v", err)
	}

	image, _, err := registry.CreateKey(hive, imagePath, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	if err := image.SetDWordValue("UseFilter", 0); err != nil {
		t.Fatal(err)
	}
	if err := update(target); err != nil {
		t.Fatal(err)
	}
	if err := update(""); err != nil {
		t.Fatal(err)
	}
	if mode, _, err := image.GetIntegerValue("UseFilter"); err != nil || mode != 0 {
		t.Fatalf("restored UseFilter = %v, %v", mode, err)
	}

	if err := update(target); err != nil {
		t.Fatal(err)
	}
	imagePolicy := []byte{1, 0, 0}
	if err := image.SetBinaryValue("MitigationOptions", imagePolicy); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(root, "upgrade", "qemu", "bin", qemuImage)
	for _, canWrite := range []bool{false, true} {
		if err := reconcileQEMUASLR(hive, imagePath, root, next, canWrite); !errors.Is(err, ErrQEMUASLRImagePolicy) {
			t.Fatalf("expected image-wide conflict (write %v), got %v", canWrite, err)
		}
	}
	if got, _, err := image.GetBinaryValue("MitigationOptions"); err != nil || !bytes.Equal(got, imagePolicy) {
		t.Fatalf("image policy changed: %x, %v", got, err)
	}
	names, err := image.ReadSubKeyNames(-1)
	if err != nil || len(names) != 1 {
		t.Fatalf("unexpected path filters after conflict: %v, %v", names, err)
	}
	if path, owned, err := readASLRFilter(image, names[0]); err != nil || !owned || path != target {
		t.Fatalf("previous filter changed: %q, owned %v, %v", path, owned, err)
	}
	if err := update(""); err != nil {
		t.Fatal(err)
	}
	if err := image.DeleteValue("MitigationOptions"); err != nil {
		t.Fatal(err)
	}
	if err := image.SetDWordValue("UseFilter", 1); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("Reims-Go-%x", sha256.Sum256([]byte(strings.ToLower(target))))
	filter, _, err := registry.CreateKey(image, name, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer registry.DeleteKey(image, name)
	defer filter.Close()
	if err := filter.SetStringValue("FilterFullPath", `C:\Other\`+qemuImage); err != nil {
		t.Fatal(err)
	}
	if err := update(target); err == nil {
		t.Fatal("unexpectedly adopted a filter for a different executable")
	}
	if _, _, err := filter.GetBinaryValue("MitigationOptions"); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("foreign filter was modified: %v", err)
	}
}
