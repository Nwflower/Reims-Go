package plugin

import (
	"archive/zip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

const testEntryBody = "#!/bin/sh\necho hi\n"

// writeTestZip builds an archive holding payload entries with the given modes so
// the extractor can be exercised without going through the package installer.
func writeTestZip(t *testing.T, path string, entries map[string]os.FileMode) {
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
		if _, err := w.Write([]byte(testEntryBody)); err != nil {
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

func TestExtractPluginZipRestoresFileModes(t *testing.T) {
	cases := []struct {
		name     string
		entry    string
		mode     os.FileMode
		wantExec bool
	}{
		{"sidecar keeps execute bits", "sidecar/reims-ctl-driver", 0o711, true},
		{"script keeps execute bits", "scripts/install.sh", 0o755, true},
		{"read-only executable keeps owner write bit", "sidecar/readonly-helper", 0o555, true},
		{"world-writable executable strips group/other write bits", "sidecar/world-writable", 0o777, true},
		{"metadata stays plain", "plugin.json", 0o644, false},
		{"checksum file stays plain", "SHA256SUMS", 0o600, false},
	}

	entries := make(map[string]os.FileMode, len(cases))
	for _, tc := range cases {
		entries[tc.entry] = tc.mode
	}

	dir := t.TempDir()
	archive := filepath.Join(dir, "plugin.zip")
	writeTestZip(t, archive, entries)

	dest := filepath.Join(dir, "out")
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := extractPluginZip(archive, dest); err != nil {
		t.Fatalf("extract: %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(dest, filepath.FromSlash(tc.entry))
			info, err := os.Stat(target)
			if err != nil {
				t.Fatalf("stat %s: %v", tc.entry, err)
			}
			body, err := os.ReadFile(target)
			if err != nil {
				t.Fatalf("read %s: %v", tc.entry, err)
			}
			if string(body) != testEntryBody {
				t.Fatalf("content of %s = %q, want %q", tc.entry, body, testEntryBody)
			}
			if info.Mode().Perm()&0o200 == 0 {
				t.Fatalf("mode of %s = %v, want owner write bit set", tc.entry, info.Mode().Perm())
			}
			if runtime.GOOS == "windows" {
				// Windows has no POSIX execute bit; restoring modes only affects the read-only flag there.
				return
			}
			gotExec := info.Mode().Perm()&0o111 != 0
			if gotExec != tc.wantExec {
				t.Fatalf("mode of %s = %v, executable = %v, want %v",
					tc.entry, info.Mode().Perm(), gotExec, tc.wantExec)
			}
			if info.Mode().Perm()&0o022 != 0 {
				t.Fatalf("mode of %s = %v, want group/other write bits cleared", tc.entry, info.Mode().Perm())
			}
		})
	}
}
