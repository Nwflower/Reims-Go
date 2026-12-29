package corectl

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutexCanonicalDirectoryAlias(t *testing.T) {
	dir := t.TempDir()
	unlock, err := takeLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for _, alias := range []string{strings.ToUpper(dir), `\\?\` + filepath.Clean(dir)} {
		release, err := takeLock(alias)
		if release != nil {
			release()
		}
		if !errors.Is(err, ErrAlreadyRunning) {
			t.Fatalf("alias %q: %v", alias, err)
		}
	}
}
