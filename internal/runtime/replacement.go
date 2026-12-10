package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/atomicfile"
)

const replaceSuffix = ".replace.tmp"

var errUnknownBackup = errors.New("unrecognized runtime replacement backup")

func isTemporaryRuntimeDirectory(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".tmp")
}

// isSafeRuntimeSegment guards filepath.Join + os.RemoveAll against manifest
// path traversal in kind or commit.
func isSafeRuntimeSegment(s string) bool {
	if len(s) == 0 || len(s) > 64 || strings.Contains(s, "..") || strings.HasSuffix(s, ".") ||
		isTemporaryRuntimeDirectory(s) || !filepath.IsLocal(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func checkRuntimeDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if wire2Redirect(info) {
		return fmt.Errorf("runtime directory is redirected: %s", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("runtime path is not a directory: %s", dir)
	}
	return nil
}

// The configured root may be redirected. Its descendants are checked in the resolved tree.
func resolveRuntimeRoot(root string) (string, error) {
	resolved, err := runtimeRootPath(root)
	if err != nil {
		return "", err
	}
	if err := checkRuntimeDirectory(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func checkRuntimeDirectoryPath(root, dir string) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("runtime path %s is outside %s", dir, root)
	}
	if err := checkRuntimeDirectory(root); err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	for _, entry := range strings.Split(rel, string(os.PathSeparator)) {
		root = filepath.Join(root, entry)
		if err := checkRuntimeDirectory(root); err != nil {
			return err
		}
	}
	return nil
}

func prepareRuntimeParent(root, final string) error {
	parent := filepath.Dir(final)
	if parent == root {
		return nil
	}
	// A flat installation may be absent while its previous version sits in the backup slot.
	if err := recoverReplacement(root, parent, DefaultKind); err != nil {
		return err
	}
	if err := checkRuntimeDirectoryPath(root, parent); errors.Is(err, os.ErrNotExist) {
		return os.Mkdir(parent, 0o755)
	} else if err != nil {
		return err
	}
	if err := checkRuntimeDirectoryName(parent, "kind"); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(parent, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("runtime kind directory is occupied by an installed runtime: %s", parent)
	}
	return nil
}

func checkRuntimeDirectoryName(dir, role string) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if actual, requested := filepath.Base(resolved), filepath.Base(dir); actual != requested {
		return fmt.Errorf("installed runtime %s directory %q differs in case from %q", role, actual, requested)
	}
	return nil
}

func checkReplacementTarget(dir, kind, id string) ([]byte, error) {
	if err := checkRuntimeDirectory(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if err := checkRuntimeDirectoryName(dir, "identifier"); err != nil {
		return nil, err
	}
	if kind == DefaultKind {
		if receipt, ok := matchingRuntimeReceipt(dir, kind, id); ok {
			return receipt, nil
		}
		children, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if strings.HasSuffix(strings.ToLower(child.Name()), replaceSuffix) {
				return nil, fmt.Errorf("runtime destination contains a nested replacement backup: %s", dir)
			}
			if !child.IsDir() || !isSafeRuntimeSegment(child.Name()) || !reRuntimeKind.MatchString(id) {
				continue
			}
			childDir := filepath.Join(dir, child.Name())
			if err := checkRuntimeDirectory(childDir); err != nil {
				continue
			}
			if receipt, err := runtimeReceiptPath(childDir); err == nil {
				if m, err := readManifest(receipt); err == nil && isNestedRuntimeReceipt(m, id, child.Name()) {
					return nil, fmt.Errorf("runtime destination contains nested versions: %s", dir)
				}
			}
		}
	}
	manifest := filepath.Join(dir, "manifest.json")
	info, err := os.Lstat(manifest)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	receipt := manifest
	if wire2Redirect(info) {
		receipt, err = runtimeReceiptPath(dir)
		if err != nil {
			return nil, err
		}
	} else if !info.Mode().IsRegular() {
		return nil, nil
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(data)
	if err == nil && m.Commit != "" && m.Commit != id && strings.EqualFold(m.Commit, id) {
		return nil, fmt.Errorf("installed runtime identifier %q differs in case from %q", m.Commit, id)
	}
	if receipt != manifest {
		if err != nil || m.Commit != id || m.Kind != "" && m.EffectiveKind() != kind {
			return nil, fmt.Errorf("cannot verify linked runtime manifest: %s", manifest)
		}
		return data, nil
	}
	return nil, nil
}

// isNestedRuntimeReceipt reports whether a nested manifest identifies an
// installed version inside parentKind/childID, including legacy receipts that
// omit either kind or commit (which List infers from the directory names) while
// ignoring unrelated auxiliary manifests such as "{}".
func isNestedRuntimeReceipt(m Manifest, parentKind, childID string) bool {
	if m.Kind == "" && m.Commit == "" {
		return false
	}
	if m.Kind != "" && m.EffectiveKind() != parentKind {
		return false
	}
	if m.Commit != "" && m.Commit != childID {
		return false
	}
	return true
}

// Older tar installs could publish a relative manifest link. Only a link to
// a regular file inside the same runtime can supply a replacement receipt.
func runtimeReceiptPath(dir string) (string, error) {
	path := filepath.Join(dir, "manifest.json")
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().IsRegular() && !wire2Redirect(info) {
		return path, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if filepath.IsLocal(link) {
			realDir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				return "", err
			}
			target, err := evalWithinDest(realDir, path, "manifest.json")
			if err != nil {
				return "", err
			}
			targetInfo, err := os.Lstat(target)
			if err != nil {
				return "", err
			}
			if targetInfo.Mode().IsRegular() && !wire2Redirect(targetInfo) {
				return target, nil
			}
		}
	}
	return "", fmt.Errorf("invalid runtime manifest: %s", path)
}

func materializeRuntimeReceipt(dir string, data []byte) error {
	return atomicfile.Write(filepath.Join(dir, "manifest.json"), data, 0o644)
}
