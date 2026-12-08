package config

import (
	"os"
	"path/filepath"
)

// RelativeDataPath recognizes paths recorded through a junction or a Windows
// short name. A missing leaf (for example a stopped VM's socket) uses its parent.
func RelativeDataPath(root, path string) (string, bool) {
	if !filepath.IsAbs(root) || !filepath.IsAbs(path) {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			root, path = resolved, target
		} else if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
			root, path = resolved, filepath.Join(parent, filepath.Base(path))
		}
	}
	rel, err := filepath.Rel(root, path)
	if err == nil && filepath.IsLocal(rel) {
		return rel, true
	}
	// A Windows junction or mapped drive may keep its spelling after
	// EvalSymlinks. Match the root directory's identity along the actual path.
	info, err := os.Stat(root)
	if err == nil {
		for dir := path; ; dir = filepath.Dir(dir) {
			if parent, err := os.Stat(dir); err == nil && os.SameFile(info, parent) {
				rel, err := filepath.Rel(dir, path)
				return rel, err == nil && filepath.IsLocal(rel)
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return "", false
}
