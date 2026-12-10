package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func matchingRuntimeReceipt(dir, kind, id string) ([]byte, bool) {
	receipt, err := runtimeReceiptPath(dir)
	if err != nil {
		return nil, false
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		return nil, false
	}
	m, err := parseManifest(data)
	if err != nil || m.Commit != id || m.Kind != "" && m.EffectiveKind() != kind {
		return nil, false
	}
	if receipt == filepath.Join(dir, "manifest.json") {
		return nil, true
	}
	return data, true
}

// RecoverReplacements runs at writable discovery, before resolving the active selection.
func RecoverReplacements(root string) error {
	return recoverReplacements(root, os.ReadDir)
}

func recoverReplacements(root string, readDir func(string) ([]os.DirEntry, error)) error {
	resolved, err := resolveRuntimeRoot(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pending := errors.New("replacement backup present")
	// A child can disappear between listing and inspection while another process holds the lock.
	if err := visitRuntimeReplacements(resolved, readDir, func(string, string) error { return pending }); err == nil {
		return nil
	}
	release, err := lockRuntimeDirectories(resolved)
	if err != nil {
		return err
	}
	defer release()
	return RecoverReplacementsLocked(resolved)
}

// RecoverReplacementsLocked reconciles the runtime tree while the caller owns its directory lock.
func RecoverReplacementsLocked(root string) error {
	resolved, err := resolveRuntimeRoot(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return visitRuntimeReplacements(resolved, os.ReadDir, func(final, kind string) error {
		err := recoverReplacement(resolved, final, kind)
		if errors.Is(err, errUnknownBackup) {
			return nil
		}
		return err
	})
}

func visitRuntimeReplacements(root string, readDir func(string) ([]os.DirEntry, error), apply func(string, string) error) error {
	entries, err := readDir(root)
	if err != nil {
		return err
	}
	check := func(parent, kind string, entry os.DirEntry) error {
		id, ok := strings.CutSuffix(entry.Name(), replaceSuffix)
		if !ok || !isSafeRuntimeSegment(id) {
			return nil
		}
		return apply(filepath.Join(parent, id), kind)
	}
	for _, entry := range entries {
		if err := check(root, DefaultKind, entry); err != nil {
			return err
		}
		kind := entry.Name()
		if !isSafeRuntimeSegment(kind) || entry.Type().IsRegular() {
			continue
		}
		dir := filepath.Join(root, kind)
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if wire2Redirect(info) {
			return fmt.Errorf("runtime directory is redirected: %s", dir)
		}
		if !info.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, "manifest.json")); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		children, err := readDir(dir)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := check(dir, kind, child); err != nil {
				return err
			}
		}
	}
	return nil
}
