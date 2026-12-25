//go:build unix

package privsock

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

func prepareDir(dir string) error {
	if dir == "" || dir == "." {
		return fmt.Errorf("unix socket directory is missing")
	}
	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	created := false
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("inspect unix socket directory %s: %w", clean, err)
		}
		if err := validateExistingAncestor(clean, true); err != nil {
			return err
		}
		if err := os.MkdirAll(clean, 0o700); err != nil {
			return fmt.Errorf("create unix socket directory %s: %w", clean, err)
		}
		created = true
		info, err = os.Lstat(clean)
		if err != nil {
			return fmt.Errorf("inspect unix socket directory %s: %w", clean, err)
		}
	}
	if err := checkPrivateDirInfo(clean, info); err != nil {
		return err
	}
	if created && info.Mode().Perm() != 0o700 {
		if err := os.Chmod(clean, 0o700); err != nil {
			return fmt.Errorf("restrict unix socket directory %s: %w", clean, err)
		}
		info, err = os.Lstat(clean)
		if err != nil {
			return fmt.Errorf("inspect unix socket directory %s: %w", clean, err)
		}
		if info.Mode().Perm() != 0o700 {
			return fmt.Errorf("unix socket directory %s is not private", clean)
		}
	}
	return nil
}

func suitableDir(dir string) bool {
	if dir == "" || dir == "." {
		return false
	}
	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	if err != nil {
		if !os.IsNotExist(err) {
			return false
		}
		return validateExistingAncestor(clean, false) == nil
	}
	if checkPrivateDirInfo(clean, info) != nil {
		return false
	}
	return unix.Access(clean, unix.W_OK|unix.X_OK) == nil
}

func checkPrivateDirInfo(dir string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("unix socket directory %s is not a private directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("unix socket directory %s is not owned by the current user", dir)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("unix socket directory %s is writable by other users", dir)
	}
	return nil
}

// validateExistingAncestor walks up from a missing target directory to the
// nearest existing ancestor and verifies it is a private, writable directory
// owned by the current user. When allowStickyRoot is true (explicit Prepare),
// creating a direct child of a sticky temp dir (e.g. /tmp/reims-go-uid) is
// allowed, whereas creating nested directories under a non-private parent is
// rejected to prevent parent-directory rename attacks.
func validateExistingAncestor(dir string, allowStickyRoot bool) error {
	cur := filepath.Dir(dir)
	hops := 1
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return fmt.Errorf("unix socket parent %s is not a directory", cur)
			}
			if unix.Access(cur, unix.W_OK|unix.X_OK) != nil {
				return fmt.Errorf("unix socket parent %s is not writable", cur)
			}
			if err := checkPrivateDirInfo(cur, info); err != nil {
				if allowStickyRoot && hops == 1 && info.Mode()&os.ModeSticky != 0 {
					return nil
				}
				return err
			}
			return nil
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("inspect unix socket parent %s: %w", cur, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return fmt.Errorf("unix socket parent for %s does not exist", dir)
		}
		cur = parent
		hops++
	}
}

func controlSocketDirs(userScope string) []string {
	var dirs []string
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		dirs = append(dirs, filepath.Join(runtimeDir, "reims-go"))
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		dirs = append(dirs, filepath.Join(cfgDir, "reims-go", "run"))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		dirs = append(dirs, filepath.Join(cacheDir, "reims-go", "run"))
	}
	if tmpDir := os.TempDir(); tmpDir != "" {
		dirs = append(dirs, filepath.Join(tmpDir, "reims-go-"+userScope))
	}
	dirs = append(dirs, filepath.Join("/tmp", fmt.Sprintf("reims-go-%d", os.Getuid())))
	return dirs
}

func vmSocketFallbackDirs() []string {
	var dirs []string
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		dirs = append(dirs, filepath.Join(runtimeDir, "reims-go", "s"))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		dirs = append(dirs, filepath.Join(cacheDir, "reims-go", "s"))
	}
	dirs = append(dirs, filepath.Join("/tmp", fmt.Sprintf("reims-go-%d", os.Getuid()), "s"))
	return dirs
}
