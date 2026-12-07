package plugin

import (
	"archive/zip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeZip builds a zip archive holding the given entries so the extractor can be
// exercised without going through the package installer.
func writeZip(t *testing.T, path string, entries map[string]os.FileMode) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, mode := range entries {
		hdr := &zip.FileHeader{Name: name, Method: zip.Store}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create header %s: %v", name, err)
		}
		if _, err := w.Write([]byte("#!/bin/sh\necho hi\n")); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
}

func TestExtractPluginZipRestoresExecutableBit(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "plugin.zip")
	// 0o711 mirrors a packaged sidecar: owner rwx, no group/other write.
	writeZip(t, archive, map[string]os.FileMode{
		"sidecar/driver": 0o711,
		"plugin.json":    0o644,
	})

	dest := filepath.Join(dir, "out")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := extractPluginZip(archive, dest); err != nil {
		t.Fatalf("extract: %v", err)
	}

	if runtime.GOOS == "windows" {
		// Windows has no POSIX execute bit; the extractor is a no-op there.
		return
	}
	info, err := os.Stat(filepath.Join(dest, "sidecar", "driver"))
	if err != nil {
		t.Fatalf("stat sidecar: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("sidecar lost its execute bit: mode = %v", info.Mode().Perm())
	}

	plain, err := os.Stat(filepath.Join(dest, "plugin.json"))
	if err != nil {
		t.Fatalf("stat plugin.json: %v", err)
	}
	if plain.Mode().Perm()&0o111 != 0 {
		t.Fatalf("non-executable entry gained execute bits: mode = %v", plain.Mode().Perm())
	}
}
