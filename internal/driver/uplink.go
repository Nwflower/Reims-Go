package driver

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/privsock"
)

// UplinkSocketPath is the only frame channel file the host manages for a VM
// whose network a plugin provides. Records and VM arguments never choose it, so
// nothing they say can point the host or QEMU at another file. The name differs
// from the bridge's so a stale bridge listener can never take it.
func UplinkSocketPath(vmDir, tmpDir, vmName string) string {
	return filepath.Clean(privsock.VMSocketPath(vmDir, tmpDir, vmName, "uplink.sock"))
}

// SameSocketPath compares two socket paths as the host's file system does.
func SameSocketPath(a, b string) bool {
	a, b = filepath.Clean(filepath.FromSlash(a)), filepath.Clean(filepath.FromSlash(b))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
