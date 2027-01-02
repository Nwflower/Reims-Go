package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// removeRuntimeDir removes payload entries before manifest.json so a transient
// Windows lock never leaves an unidentified .replace.tmp directory behind.
func removeRuntimeDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), "manifest.json") {
			continue
		}
		if err := removePathWithRetry(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return removePathWithRetry(dir)
}

func removePathWithRetry(path string) error {
	var err error
	for i := range 8 {
		if err = os.RemoveAll(path); err == nil || !isTransientWindowsRenameErr(err) {
			return err
		}
		time.Sleep(time.Duration(50*(i+1)) * time.Millisecond)
	}
	return err
}

func isPartialFyRunBackup(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	allowed := map[string]bool{
		"bin/fyrun.exe":                                               true,
		"bin/fyrun":                                                   true,
		"bin/reims-vmm.exe":                                           true,
		"bin/reims-vmm":                                               true,
		"bin/reims_vgpu_c.dll":                                        true,
		"bin/reims-vgpu-compile.exe":                                  true,
		"bin/reims-vgpu-compile":                                      true,
		"bin/reims-restore.exe":                                       true,
		"bin/reims-restore":                                           true,
		"share/reimsgraphics.rom":                                     true,
		"share/arm64/reimsgraphics.elf":                               true,
		"share/arm64/graft-arm64e.kext/contents/info.plist":           true,
		"share/arm64/graft-arm64e.kext/contents/macos/graft":          true,
		"share/arm64/reimsgraphics.kext/contents/info.plist":          true,
		"share/arm64/reimsgraphics.kext/contents/macos/reimsgraphics": true,
		"share/arm64/rgfxgate.kext/contents/info.plist":               true,
		"share/arm64/rgfxgate.kext/contents/macos/rgfxgate":           true,
		"license":                true,
		"third_party_notices.md": true,
	}
	ok := true
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			ok = false
			return walkErr
		}
		if p == dir {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			ok = false
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || !allowed[strings.ToLower(filepath.ToSlash(rel))] {
			ok = false
			return filepath.SkipAll
		}
		return nil
	})
	return err == nil && ok
}
