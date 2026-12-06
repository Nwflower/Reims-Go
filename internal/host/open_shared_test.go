//go:build windows

package host

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenFileSharedRead(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "qemu.log")
	dst := filepath.Join(dir, "qemu.previous.log")
	const original = "previous VM startup\n"
	if err := os.WriteFile(src, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenFileSharedRead(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(src, dst); err != nil {
		t.Fatalf("rotate log while open: %v", err)
	}
	if err := os.WriteFile(src, []byte("next VM startup\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(f)
	if err != nil || string(content) != original {
		t.Fatalf("open handle after rotation = %q, %v, want %q", content, err, original)
	}
}

func TestOpenFileSharedReadLongPath(t *testing.T) {
	dir := t.TempDir()
	for len(dir) <= 260 {
		dir = filepath.Join(dir, strings.Repeat("logs", 16))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "qemu.log")
	const want = "long-path VM startup\n"
	if err := os.WriteFile(path, []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenFileSharedRead(path)
	if err != nil {
		t.Fatalf("open %d-character path: %v", len(path), err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil || string(got) != want {
		t.Fatalf("read %d-character path = %q, %v, want %q", len(path), got, err, want)
	}
	t.Logf("read log through a %d-character path", len(path))
}

func TestExtendedLengthPath(t *testing.T) {
	component := strings.Repeat("a", 244)
	drive := `D:\` + component + `\qemu.log`
	unc := `\\server\share\` + component + `\qemu.log`
	for _, tc := range []struct{ name, path, want string }{
		{"short", `D:\VM\qemu.log`, `D:\VM\qemu.log`},
		{"below threshold", `D:\` + component, `D:\` + component},
		{"at threshold", `D:\` + component + "a", `\\?\D:\` + component + "a"},
		{"drive", drive, `\\?\` + drive},
		{"UNC", unc, `\\?\UNC\` + unc[2:]},
		{"forward slashes", `//server/share/` + component + `/old/../qemu.log`, `\\?\UNC\` + unc[2:]},
		{"already extended", `\\?\` + drive, `\\?\` + drive},
		{"already extended UNC", `\\?\UNC\` + unc[2:], `\\?\UNC\` + unc[2:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := toExtendedLengthPath(tc.path); got != tc.want {
				t.Errorf("toExtendedLengthPath(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}
