package qmp

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

// SocketLocation uses the runtime's own TEMP, which may differ from the host's.
type SocketLocation struct {
	Directory, Name, TempDir, Reported string
}

// Resolve trusts the inspected VM's show output. Older ctl releases omit it.
func (s SocketLocation) Resolve() string {
	if s.Reported != "" {
		return s.Reported
	}
	paths := s.Candidates()
	for _, path := range paths {
		if _, err := os.Lstat(path); err == nil {
			return path
		}
	}
	return paths[0]
}

// Candidates includes all historical locations for pre-launch liveness checks.
func (s SocketLocation) Candidates() []string {
	if s.TempDir == "" {
		s.TempDir = os.TempDir()
	}
	var paths []string
	if s.Reported != "" {
		paths = append(paths, s.Reported)
	}
	for _, path := range append(s.externalSockets(), SocketPathForVM(s.Directory, s.Name, s.TempDir), SocketPath(s.Directory)) {
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

func socketName(key string) string {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(key))
	return fmt.Sprintf("%016x.qmp", hash.Sum64())
}

// SocketPath is the in-directory socket used by stambha and older reims-ctl.
func SocketPath(vmDir string) string {
	return filepath.Join(vmDir, "qmp.sock")
}

// SocketPathForVM covers legacy name-based sockets for long VM paths.
func SocketPathForVM(vmDir, vmName, tmpDir string) string {
	own := SocketPath(vmDir)
	if len(own) < 100 || vmName == "" {
		return own
	}
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}
	const maxSocketPath = 103
	runtimeDir := filepath.Join(tmpDir, "reims-ctl")
	if named := filepath.Join(runtimeDir, vmName+".qmp"); len(named) <= maxSocketPath {
		return named
	}
	shortName := socketName(vmName)
	hashed := filepath.Join(runtimeDir, shortName)
	if len(hashed) > maxSocketPath && runtime.GOOS != "windows" {
		return filepath.Join("/tmp/reims-ctl", shortName)
	}
	return hashed
}
