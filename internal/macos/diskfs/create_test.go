package diskfs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildGPTFAT32RoundTrip(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	for _, item := range []struct {
		rel  string
		body string
	}{
		{"EFI/BOOT/BOOTx64.efi", "boot-binary"},
		{"EFI/OC/config.plist", "<plist><dict/></plist>"},
		{"com.apple.recovery.boot/BaseSystem.chunklist", strings.Repeat("chunk", 1024)},
	} {
		p := filepath.Join(src, filepath.FromSlash(item.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(item.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	img := filepath.Join(tmp, "esp.img")
	if err := BuildGPTFAT32(src, img, "RECOVERY", 36<<20); err != nil {
		t.Fatalf("BuildGPTFAT32: %v", err)
	}

	f, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	esp, err := FindGPTPartitionByType(NewFileReader(f), ESPTypeGUID)
	if err != nil {
		t.Fatalf("FindGPTPartitionByType: %v", err)
	}
	fs, err := OpenFAT32(NewFileReader(f), esp.ByteOffset())
	if err != nil {
		t.Fatalf("OpenFAT32: %v", err)
	}

	checkFile := func(parts []string, want string) {
		t.Helper()
		dirCluster := fs.RootCluster
		for i, name := range parts {
			ent, err := fs.FindInDir(dirCluster, name)
			if err != nil || ent == nil {
				t.Fatalf("FindInDir(%q): %v / %v", name, ent, err)
			}
			if i+1 < len(parts) {
				dirCluster = ent.FirstCluster
				continue
			}
			got, err := fs.ReadChain(ent.FirstCluster, int64(ent.Size))
			if err != nil {
				t.Fatalf("ReadChain(%q): %v", name, err)
			}
			if string(got) != want {
				t.Fatalf("%s content mismatch: got %d bytes, want %d bytes", name, len(got), len(want))
			}
		}
	}

	checkFile([]string{"EFI", "BOOT", "BOOTx64.efi"}, "boot-binary")
	checkFile([]string{"EFI", "OC", "config.plist"}, "<plist><dict/></plist>")
	checkFile([]string{"com.apple.recovery.boot", "BaseSystem.chunklist"}, strings.Repeat("chunk", 1024))
}

func TestBuildGPTFAT32LFNMultipleOf13Boundary(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	sub := filepath.Join(src, "exact13dirnam") // 13 chars
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	want := make(map[string]string)
	// Create 60 files with exact 13-char and 26-char LFN names to cross multiple
	// 4096-byte directory cluster boundaries right next to subsequent file data.
	for i := range 30 {
		name13 := fmt.Sprintf("file_%04d.txt", i)                  // len == 13
		name26 := fmt.Sprintf("long_file_name_idx_%03d.bin", i)    // len == 26
		if len(name13) != 13 || len(name26) != 26 {
			t.Fatalf("unexpected test name lengths: %d, %d", len(name13), len(name26))
		}
		b13 := fmt.Sprintf("payload-13-%04d", i)
		b26 := fmt.Sprintf("payload-26-%04d", i)
		if err := os.WriteFile(filepath.Join(sub, name13), []byte(b13), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, name26), []byte(b26), 0o644); err != nil {
			t.Fatal(err)
		}
		want[name13] = b13
		want[name26] = b26
	}
	// Add a trailing file in root so any directory cluster overflow would corrupt it.
	sentinel := strings.Repeat("SENTINEL-DATA-0123456789-", 400)
	if err := os.WriteFile(filepath.Join(src, "zz_trailing_file_26char.dat"), []byte(sentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	img := filepath.Join(tmp, "lfn13.img")
	if err := BuildGPTFAT32(src, img, "LFNTEST", 36<<20); err != nil {
		t.Fatalf("BuildGPTFAT32: %v", err)
	}

	f, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	esp, err := FindGPTPartitionByType(NewFileReader(f), ESPTypeGUID)
	if err != nil {
		t.Fatalf("FindGPTPartitionByType: %v", err)
	}
	fs, err := OpenFAT32(NewFileReader(f), esp.ByteOffset())
	if err != nil {
		t.Fatalf("OpenFAT32: %v", err)
	}

	dirEnt, err := fs.FindInDir(fs.RootCluster, "exact13dirnam")
	if err != nil || dirEnt == nil {
		t.Fatalf("FindInDir(exact13dirnam): %v / %v", dirEnt, err)
	}
	for name, body := range want {
		ent, err := fs.FindInDir(dirEnt.FirstCluster, name)
		if err != nil || ent == nil {
			t.Fatalf("FindInDir(%q): %v / %v", name, ent, err)
		}
		got, err := fs.ReadChain(ent.FirstCluster, int64(ent.Size))
		if err != nil {
			t.Fatalf("ReadChain(%q): %v", name, err)
		}
		if string(got) != body {
			t.Fatalf("%s content mismatch: got %q, want %q", name, string(got), body)
		}
	}

	trailEnt, err := fs.FindInDir(fs.RootCluster, "zz_trailing_file_26char.dat")
	if err != nil || trailEnt == nil {
		t.Fatalf("FindInDir(trailing): %v / %v", trailEnt, err)
	}
	gotTrail, err := fs.ReadChain(trailEnt.FirstCluster, int64(trailEnt.Size))
	if err != nil || string(gotTrail) != sentinel {
		t.Fatalf("trailing file corrupted: err=%v len=%d want=%d", err, len(gotTrail), len(sentinel))
	}
}
