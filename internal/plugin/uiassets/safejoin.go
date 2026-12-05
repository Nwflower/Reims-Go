package uiassets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func pathWithinRoot(root, candidate string) bool {
	if runtime.GOOS == "windows" {
		r := strings.ToLower(root)
		c := strings.ToLower(candidate)
		return c == r || strings.HasPrefix(c, r+string(os.PathSeparator))
	}
	return candidate == root || strings.HasPrefix(candidate, root+string(os.PathSeparator))
}

// SafeJoin joins rel under root and verifies that neither lexical traversal
// nor symlinks / NTFS junctions escape root.
func SafeJoin(root, rel string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve root path: %w", err)
	}
	cleanRoot := filepath.Clean(absRoot)
	joined := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(rel)))
	if !pathWithinRoot(cleanRoot, joined) {
		return "", fmt.Errorf("path traversal blocked: %q", rel)
	}
	evalRoot := cleanRoot
	if r, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		evalRoot = filepath.Clean(r)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("evaluate root path: %w", err)
	}

	evalJoined, err := filepath.EvalSymlinks(joined)
	if err == nil {
		evalJoined = filepath.Clean(evalJoined)
		if !pathWithinRoot(evalRoot, evalJoined) {
			return "", fmt.Errorf("symlink traversal blocked: %q", rel)
		}
		return evalJoined, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("evaluate path %q: %w", rel, err)
	}

	cur := joined
	var tail []string
	for cur != cleanRoot {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if evalAnc, aErr := filepath.EvalSymlinks(cur); aErr == nil {
			evalAnc = filepath.Clean(evalAnc)
			if !pathWithinRoot(evalRoot, evalAnc) {
				return "", fmt.Errorf("symlink ancestor traversal blocked: %q", rel)
			}
			for i := len(tail) - 1; i >= 0; i-- {
				evalAnc = filepath.Join(evalAnc, tail[i])
			}
			return evalAnc, nil
		} else if !errors.Is(aErr, os.ErrNotExist) {
			return "", fmt.Errorf("evaluate ancestor path %q: %w", rel, aErr)
		}
	}
	return joined, nil
}
