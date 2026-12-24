package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSupportsUSBRedirProbeAndCache(t *testing.T) {
	dir := t.TempDir()
	r := Installed{Dir: dir}
	qemuPath := r.QemuPath()
	if err := os.MkdirAll(filepath.Dir(qemuPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(qemuPath, []byte("fake-qemu-v1"), 0o755); err != nil {
		t.Fatalf("write fake qemu: %v", err)
	}

	orig := runUSBRedirProbe
	t.Cleanup(func() {
		runUSBRedirProbe = orig
		usbRedirProbeCache.Delete(qemuPath)
	})
	usbRedirProbeCache.Delete(qemuPath)

	calls := 0
	runUSBRedirProbe = func(context.Context, string) ([]byte, error) {
		calls++
		return []byte("usb-redir options:\n  chardev=<str>\n"), nil
	}

	if !r.SupportsUSBRedir(context.Background()) {
		t.Fatal("expected SupportsUSBRedir to return true")
	}
	if !r.SupportsUSBRedir(context.Background()) {
		t.Fatal("expected cached SupportsUSBRedir to return true")
	}
	if calls != 1 {
		t.Fatalf("expected 1 probe call due to cache, got %d", calls)
	}

	// Updating binary size invalidates the cache.
	if err := os.WriteFile(qemuPath, []byte("fake-qemu-v2-no-usbredir"), 0o755); err != nil {
		t.Fatalf("rewrite fake qemu: %v", err)
	}
	runUSBRedirProbe = func(context.Context, string) ([]byte, error) {
		calls++
		return []byte("Device 'usb-redir' not found\n"), nil
	}
	if r.SupportsUSBRedir(context.Background()) {
		t.Fatal("expected SupportsUSBRedir to return false when output lacks chardev")
	}
	if calls != 2 {
		t.Fatalf("expected 2 probe calls after file change, got %d", calls)
	}
}

func TestSupportsUSBRedirMissingAndError(t *testing.T) {
	missing := Installed{Dir: t.TempDir()}
	if missing.SupportsUSBRedir(context.Background()) {
		t.Fatal("expected false for missing qemu binary")
	}

	dir := t.TempDir()
	r := Installed{Dir: dir}
	qemuPath := r.QemuPath()
	if err := os.MkdirAll(filepath.Dir(qemuPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(qemuPath, []byte("fake"), 0o755); err != nil {
		t.Fatalf("write: %v", err)
	}

	orig := runUSBRedirProbe
	t.Cleanup(func() {
		runUSBRedirProbe = orig
		usbRedirProbeCache.Delete(qemuPath)
	})
	usbRedirProbeCache.Delete(qemuPath)
	runUSBRedirProbe = func(context.Context, string) ([]byte, error) {
		return []byte("chardev=<str>"), errors.New("exit status 1")
	}
	if r.SupportsUSBRedir(context.Background()) {
		t.Fatal("expected false when probe returns error")
	}
}
