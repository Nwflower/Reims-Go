package qmp

import (
	"os"
	"path/filepath"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

// reims-ctl 001c9e074b, paths.rs:153-181 and vm.rs:2080-2118.
// Windows sun_path needs a terminating NUL. Prefer TEMP for encoding only
// when it is ASCII and LOCALAPPDATA isn't.
func (s SocketLocation) externalSockets() []string {
	local := os.Getenv("LOCALAPPDATA")
	if !filepath.IsAbs(local) {
		home := os.Getenv("USERPROFILE")
		if home == "" {
			home = `\`
		}
		local = filepath.Join(home, "AppData", "Local")
	}
	name := socketName(canonicalSocketDir(s.Directory))
	short := filepath.Join(s.TempDir, "reims-ctl", name)
	primary := filepath.Join(local, "reims-ctl", "run", name)
	if len(primary) > 107 || (!ascii(local) && ascii(short)) {
		return []string{short}
	}
	return []string{primary, short}
}

func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// Match std::fs::canonicalize, including the verbatim path prefix and case.
// On failure Rust hashes the original bytes without cleaning separators.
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
