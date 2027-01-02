package budget

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// validateOwnedVMDir ensures dir is an existing, non-symlink real directory
// strictly contained under allowedRoot (e.g. <dataRoot>/vms), preventing
// host-wide attribute mutations outside VM-owned storage.
func validateOwnedVMDir(allowedRoot, dir string) (string, error) {
	rootClean := filepath.Clean(strings.TrimSpace(allowedRoot))
	dirClean := filepath.Clean(strings.TrimSpace(dir))
	if rootClean == "" || !filepath.IsAbs(rootClean) {
		return "", fmt.Errorf("allowed VM root must be an absolute path: %q", allowedRoot)
	}
	if dirClean == "" || !filepath.IsAbs(dirClean) {
		return "", fmt.Errorf("VM directory must be an absolute path: %q", dir)
	}
	realRoot, err := filepath.EvalSymlinks(rootClean)
	if err != nil {
		return "", fmt.Errorf("resolve VM root %s: %w", rootClean, err)
	}
	lst, err := os.Lstat(dirClean)
	if err != nil {
		return "", fmt.Errorf("stat VM directory %s: %w", dirClean, err)
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.IsDir() {
		return "", fmt.Errorf("%s must be a real non-symlink directory", dirClean)
	}
	realDir, err := filepath.EvalSymlinks(dirClean)
	if err != nil {
		return "", fmt.Errorf("resolve VM directory %s: %w", dirClean, err)
	}
	rel, err := filepath.Rel(realRoot, realDir)
	if err != nil {
		return "", fmt.Errorf("compare %s against %s: %w", realDir, realRoot, err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("VM directory %s is outside allowed VM root %s", realDir, realRoot)
	}
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.VolumeName(realRoot), filepath.VolumeName(realDir)) {
		return "", fmt.Errorf("VM directory %s is on a different volume from %s", realDir, realRoot)
	}
	return realDir, nil
}
