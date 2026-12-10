package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func findBundleRoot(dir string) (string, error) {
	if _, err := os.Lstat(filepath.Join(dir, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
		return dir, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		if err := checkRuntimeDirectory(sub); err != nil {
			return "", err
		}
		if _, err := os.Lstat(filepath.Join(sub, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
			return sub, err
		}
	}
	return "", errors.New("manifest.json not found in extracted runtime archive")
}

func archivePathKey(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

func plainArchiveFile(bundle, rel string, links map[string]struct{}, requireNonempty bool) (string, error) {
	fp, root, err := safeExtractPath(bundle, rel)
	if err != nil || root {
		return "", fmt.Errorf("invalid required file %s", rel)
	}
	if err := checkRuntimeDirectoryPath(bundle, filepath.Dir(fp)); err != nil {
		return "", fmt.Errorf("required file %s: %w", rel, err)
	}
	info, err := os.Lstat(fp)
	if err != nil {
		return "", fmt.Errorf("required file %s: %w", rel, err)
	}
	if !info.Mode().IsRegular() || wire2Redirect(info) || requireNonempty && info.Size() == 0 {
		return "", fmt.Errorf("invalid required file %s", rel)
	}
	resolved, err := filepath.EvalSymlinks(fp)
	if err != nil {
		return "", fmt.Errorf("required file %s: %w", rel, err)
	}
	if _, linked := links[archivePathKey(resolved)]; linked {
		return "", fmt.Errorf("invalid required file %s: archive declares a link", rel)
	}
	return fp, nil
}

func verifyArchiveHashes(bundle string, hashes map[string]string) error {
	for rel, expected := range hashes {
		fp, root, err := safeExtractPath(bundle, rel)
		if err != nil || root {
			return fmt.Errorf("invalid manifest hash path %q", rel)
		}
		fp, err = evalWithinDest(bundle, fp, rel)
		if err != nil {
			return err
		}
		got, err := fileSHA256(fp)
		if err != nil {
			return fmt.Errorf("hash %s: %w", rel, err)
		}
		if !strings.EqualFold(got, expected) {
			return fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s", rel, expected, got)
		}
	}
	return nil
}
