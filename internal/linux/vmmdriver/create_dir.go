package vmmdriver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CreateVMDirectory claims a new Linux or Android VM directory. Only its
// parents may already exist. Resolve nested paths beneath the driver root
// so a symlink in a custom directory cannot redirect creation outside it.
func CreateVMDirectory(dataRoot, driverRoot, name, customDir string) (string, error) {
	if dataRoot == "" {
		return "", errors.New("data root is not configured")
	}
	driverRoot = filepath.FromSlash(driverRoot)
	base := filepath.Join(dataRoot, driverRoot)
	dir := filepath.Join(base, name)
	if custom := strings.TrimSpace(customDir); custom != "" {
		dir = filepath.Clean(custom)
	}
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("VM directory %q must reside inside %q", dir, base)
	}
	if err := os.MkdirAll(dataRoot, 0o755); err != nil {
		return "", err
	}
	data, err := os.OpenRoot(dataRoot)
	if err != nil {
		return "", err
	}
	defer data.Close()
	if err := data.MkdirAll(driverRoot, 0o755); err != nil {
		return "", err
	}
	root, err := data.OpenRoot(driverRoot)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		return "", err
	}
	if err := root.Mkdir(rel, 0o755); err != nil {
		return "", fmt.Errorf("create VM directory %q: %w", dir, err)
	}
	return dir, nil
}

// Record only successfully created paths, in creation order. Removing a
// nonempty directory must fail if another writer added anything to it.
type createdPaths []string

func (p *createdPaths) add(path string) { *p = append(*p, path) }

func (p *createdPaths) rollback() {
	for i := len(*p) - 1; i >= 0; i-- {
		_ = os.Remove((*p)[i])
	}
}

func (p *createdPaths) writeFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	p.add(path)
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
