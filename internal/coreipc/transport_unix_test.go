//go:build unix

package coreipc

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSocketModesAndCleanup(t *testing.T) {
	var cfg Config
	cfg.Token.Generate()
	l := listenTest(t, cfg)
	path := l.Endpoint()
	dir := filepath.Dir(path)
	for p, want := range map[string]os.FileMode{dir: 0700, path: 0600} {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != want {
			t.Fatalf("mode %s: %v %v", p, info, err)
		}
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Dial(t.Context(), path); !errors.Is(err, ErrAuth) {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("socket directory left behind")
	}
}
