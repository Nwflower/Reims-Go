package guestlink

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCopyFileAtomicPreservesExistingFilesAndReadableMode(t *testing.T) {
	shared := t.TempDir()
	srcDir := t.TempDir()
	firstSrc := filepath.Join(srcDir, "notes.txt")
	if err := os.WriteFile(firstSrc, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}

	name1, err := CopyFileAtomic(shared, firstSrc)
	if err != nil {
		t.Fatalf("first CopyFileAtomic: %v", err)
	}
	if name1 != "notes.txt" {
		t.Fatalf("name1 = %q, want notes.txt", name1)
	}

	// Delivering another file with the same base name must NOT overwrite notes.txt.
	if err := os.WriteFile(firstSrc, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}
	name2, err := CopyFileAtomic(shared, firstSrc)
	if err != nil {
		t.Fatalf("second CopyFileAtomic: %v", err)
	}
	if name2 != "notes (1).txt" {
		t.Fatalf("name2 = %q, want notes (1).txt", name2)
	}
	got1, err := os.ReadFile(filepath.Join(shared, name1))
	if err != nil || string(got1) != "first" {
		t.Fatalf("original file overwritten: %q (%v)", got1, err)
	}
	got2, err := os.ReadFile(filepath.Join(shared, name2))
	if err != nil || string(got2) != "second" {
		t.Fatalf("second file contents = %q (%v)", got2, err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(filepath.Join(shared, name1))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o044 != 0o044 {
			t.Fatalf("delivered file mode = %o, want world/group readable (0644)", st.Mode().Perm())
		}
	}
}

func TestPublishNoReplaceWithoutHardLinks(t *testing.T) {
	dir := t.TempDir()
	noLink := func(string, string) error { return errors.New("hard links unsupported") }
	tmp, dst := filepath.Join(dir, "tmp"), filepath.Join(dir, "dst")
	if err := os.WriteFile(tmp, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishNoReplace(noLink, tmp, dst); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishNoReplace(noLink, tmp, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing target: %v", err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "new" {
		t.Fatalf("target = %q, %v", got, err)
	}
	if got, err := os.ReadFile(tmp); err != nil || string(got) != "second" {
		t.Fatalf("temporary file = %q, %v", got, err)
	}
}
