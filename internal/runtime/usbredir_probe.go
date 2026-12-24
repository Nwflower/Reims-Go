package runtime

import (
	"context"
	"os"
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

// SupportsUSBRedir probes whether the runtime's QEMU binary supports the
// usb-redir device, caching the result by path, mtime, and size.
func (r Installed) SupportsUSBRedir(ctx context.Context) bool {
	qemuPath := r.QemuPath()
	if qemuPath == "" {
		return false
	}
	info, err := os.Stat(qemuPath)
	if err != nil || info.IsDir() {
		return false
	}
	modTime := info.ModTime().UnixNano()
	size := info.Size()
	if cached, ok := usbRedirProbeCache.Load(qemuPath); ok {
		entry := cached.(usbRedirProbeCacheEntry)
		if entry.modTime == modTime && entry.size == size {
			return entry.supported
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runUSBRedirProbe(probeCtx, qemuPath)
	supported := err == nil && strings.Contains(string(out), "chardev")
	usbRedirProbeCache.Store(qemuPath, usbRedirProbeCacheEntry{
		modTime:   modTime,
		size:      size,
		supported: supported,
	})
	return supported
}
