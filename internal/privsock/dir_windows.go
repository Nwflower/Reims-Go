//go:build windows

package privsock

import (
	"fmt"
	"os"
	"path/filepath"
)

func prepareDir(dir string) error {
	if dir == "" || dir == "." {
		return fmt.Errorf("unix socket directory is missing")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create unix socket directory %s: %w", dir, err)
	}
	return nil
}

func suitableDir(string) bool { return true }

func controlSocketDirs(userScope string) []string {
	if tmpDir := os.TempDir(); tmpDir != "" {
		return []string{filepath.Join(tmpDir, "reims-go-"+userScope)}
	}
	return nil
}

func vmSocketFallbackDirs() []string {
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return []string{filepath.Join(cacheDir, "reims-go", "s")}
	}
	return nil
}
