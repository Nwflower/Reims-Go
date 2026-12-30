package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/executil"
)

type usbRedirProbeCacheEntry struct {
	modTime   int64
	size      int64
	supported bool
}

var (
	usbRedirProbeCache sync.Map
	runUSBRedirProbe   = func(ctx context.Context, qemuPath string) ([]byte, error) {
		return executil.RunHidden(ctx, nil, qemuPath, "-device", "usb-redir,help")
	}
)

// ProbeUSBRedir probes whether the runtime's QEMU binary supports the
// usb-redir device. Definitive supported/unsupported results are cached by
// path, mtime, and size. Transient probe failures (such as timeouts, context
// cancellation, or process-launch errors) are returned as errors and never
// cached so a later call can retry.
func (r Installed) ProbeUSBRedir(ctx context.Context) (bool, error) {
	qemuPath := r.QemuPath()
	if qemuPath == "" {
		return false, nil
	}
	info, err := os.Stat(qemuPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.IsDir() {
		return false, nil
	}
	modTime := info.ModTime().UnixNano()
	size := info.Size()
	if cached, ok := usbRedirProbeCache.Load(qemuPath); ok {
		entry := cached.(usbRedirProbeCacheEntry)
		if entry.modTime == modTime && entry.size == size {
			return entry.supported, nil
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runUSBRedirProbe(probeCtx, qemuPath)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if probeCtx.Err() != nil {
		return false, probeCtx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false, err
	}
	if err != nil {
		if isDefinitiveUnsupportedUSBRedirOutput(out, err) {
			usbRedirProbeCache.Store(qemuPath, usbRedirProbeCacheEntry{
				modTime:   modTime,
				size:      size,
				supported: false,
			})
			return false, nil
		}
		return false, err
	}
	supported := strings.Contains(string(out), "chardev")
	usbRedirProbeCache.Store(qemuPath, usbRedirProbeCacheEntry{
		modTime:   modTime,
		size:      size,
		supported: supported,
	})
	return supported, nil
}

// SupportsUSBRedir reports whether the runtime's QEMU binary supports the
// usb-redir device, returning false on unsupported binaries or transient probe
// errors (without caching transient failures).
func (r Installed) SupportsUSBRedir(ctx context.Context) bool {
	supported, err := r.ProbeUSBRedir(ctx)
	return err == nil && supported
}

func isDefinitiveUnsupportedUSBRedirOutput(out []byte, err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	low := strings.ToLower(string(out))
	return strings.Contains(low, "not found") ||
		strings.Contains(low, "not a valid device") ||
		strings.Contains(low, "unknown") ||
		strings.Contains(low, "no driver")
}
