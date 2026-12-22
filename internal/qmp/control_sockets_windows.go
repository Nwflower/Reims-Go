package qmp

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/windows"
)

// ControlSockets returns candidate QMP socket paths for a VM directory,
// matching both the canonical long-path fallback and earlier ctl releases that
// hashed the VM name instead of its canonical directory.
func ControlSockets(dir, name, tmp string) []string {
	own := SocketPath(dir)
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(canonicalSocketDir(dir)))
	outside := filepath.Join(tmp, "reims-ctl", fmt.Sprintf("%016x.qmp", hash.Sum64()))
	legacy := SocketPathForVM(dir, name, tmp)
	if len(own) >= 100 {
		return slices.Compact([]string{outside, legacy, own})
	}
	return []string{own, outside}
}

func canonicalSocketDir(dir string) string {
	f, err := os.Open(dir)
	if err != nil {
		return dir
	}
	defer f.Close()
	var path [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &path[0], uint32(len(path)), 0)
	if err != nil || n >= uint32(len(path)) {
		return dir
	}
	return windows.UTF16ToString(path[:n])
}
