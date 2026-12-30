package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProbeUSBRedirCacheAndInvalidation(t *testing.T) {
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

	supported, err := r.ProbeUSBRedir(context.Background())
	if err != nil || !supported {
		t.Fatalf("ProbeUSBRedir = (%v, %v), want (true, nil)", supported, err)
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
	supported, err = r.ProbeUSBRedir(context.Background())
	if err != nil || supported {
		t.Fatalf("ProbeUSBRedir after binary change = (%v, %v), want (false, nil)", supported, err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 probe calls after file change, got %d", calls)
	}
	// Definitive unsupported result is cached.
	supported, err = r.ProbeUSBRedir(context.Background())
	if err != nil || supported {
		t.Fatalf("cached unsupported ProbeUSBRedir = (%v, %v), want (false, nil)", supported, err)
	}
	if calls != 2 {
		t.Fatalf("expected cached unsupported result to stay at 2 calls, got %d", calls)
	}
}

func TestProbeUSBRedirDoesNotCacheTransientErrors(t *testing.T) {
	dir := t.TempDir()
	r := Installed{Dir: dir}
	qemuPath := r.QemuPath()
	if err := os.MkdirAll(filepath.Dir(qemuPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(qemuPath, []byte("fake-qemu-transient"), 0o755); err != nil {
		t.Fatalf("write: %v", err)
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
		switch calls {
		case 1:
			return nil, context.DeadlineExceeded
		case 2:
			return nil, errors.New("temporary fork error")
		default:
			return []byte("usb-redir options:\n  chardev=<str>\n"), nil
		}
	}

	// Timeout must NOT be cached.
	supported, err := r.ProbeUSBRedir(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) || supported {
		t.Fatalf("call 1 = (%v, %v), want (false, DeadlineExceeded)", supported, err)
	}
	// Generic launch error must NOT be cached.
	supported, err = r.ProbeUSBRedir(context.Background())
	if err == nil || supported {
		t.Fatalf("call 2 = (%v, %v), want (false, error)", supported, err)
	}
	// Third call succeeds and caches true.
	supported, err = r.ProbeUSBRedir(context.Background())
	if err != nil || !supported {
		t.Fatalf("call 3 = (%v, %v), want (true, nil)", supported, err)
	}
	// Fourth call hits cache.
	supported, err = r.ProbeUSBRedir(context.Background())
	if err != nil || !supported {
		t.Fatalf("call 4 = (%v, %v), want (true, nil)", supported, err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 probe calls (2 transient retries + 1 cached success), got %d", calls)
	}
}

func TestProbeUSBRedirCanceledContextDoesNotCache(t *testing.T) {
	dir := t.TempDir()
	r := Installed{Dir: dir}
	qemuPath := r.QemuPath()
	if err := os.MkdirAll(filepath.Dir(qemuPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(qemuPath, []byte("fake-qemu-cancel"), 0o755); err != nil {
		t.Fatalf("write: %v", err)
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

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if supported, err := r.ProbeUSBRedir(canceled); !errors.Is(err, context.Canceled) || supported {
		t.Fatalf("canceled ProbeUSBRedir = (%v, %v), want (false, Canceled)", supported, err)
	}
	if calls != 0 {
		t.Fatalf("expected 0 probe calls for pre-canceled ctx, got %d", calls)
	}
	if supported, err := r.ProbeUSBRedir(context.Background()); err != nil || !supported {
		t.Fatalf("subsequent ProbeUSBRedir = (%v, %v), want (true, nil)", supported, err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 probe call after canceled attempt, got %d", calls)
	}
}

func TestProbeUSBRedirMissingBinary(t *testing.T) {
	missing := Installed{Dir: t.TempDir()}
	supported, err := missing.ProbeUSBRedir(context.Background())
	if err != nil || supported {
		t.Fatalf("missing binary ProbeUSBRedir = (%v, %v), want (false, nil)", supported, err)
	}
}
