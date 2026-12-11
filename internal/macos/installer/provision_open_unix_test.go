//go:build !windows

package installer

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUnixStagedWipeRequiresMatchingRecord(t *testing.T) {
	vmDir := t.TempDir()

	// Unrelated files sharing the staging prefix must never be wiped or deleted.
	notesPath := filepath.Join(vmDir, unixWipeStagingPrefix+"notes")
	hexNoRecPath := filepath.Join(vmDir, unixWipeStagingPrefix+"0123456789abcdef")
	if err := os.WriteFile(notesPath, []byte("user-notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hexNoRecPath, []byte("unmarked-hex"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A genuine staged wipe file with a matching record must be detected and wiped.
	stagedName := unixWipeStagingPrefix + "fedcba9876543210"
	stagedPath := filepath.Join(vmDir, stagedName)
	if err := os.WriteFile(stagedPath, []byte("secret-hash-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	if err := unix.Lstat(stagedPath, &st); err != nil {
		t.Fatal(err)
	}
	recPath := stagedPath + unixWipeStagingRecordSuffix
	if err := os.WriteFile(recPath, []byte(formatUnixWipeRecord(stagedName, uint64(st.Dev), uint64(st.Ino))), 0o600); err != nil {
		t.Fatal(err)
	}

	// A file whose record points to a different inode must not be wiped.
	mismatchName := unixWipeStagingPrefix + "aaaaaaaaaaaaaaaa"
	mismatchPath := filepath.Join(vmDir, mismatchName)
	if err := os.WriteFile(mismatchPath, []byte("different-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mismatchPath+unixWipeStagingRecordSuffix, []byte(formatUnixWipeRecord(mismatchName, uint64(st.Dev), uint64(st.Ino)+999999)), 0o600); err != nil {
		t.Fatal(err)
	}

	if !HasProvisionWipePending(vmDir) {
		t.Fatal("expected HasProvisionWipePending=true for recorded staged wipe file")
	}
	if err := WipeStagedProvisionMedia(vmDir); err != nil {
		t.Fatalf("WipeStagedProvisionMedia failed: %v", err)
	}

	if _, err := os.Lstat(stagedPath); !os.IsNotExist(err) {
		t.Fatalf("recorded staged file should have been wiped and removed, got %v", err)
	}
	if _, err := os.Lstat(recPath); !os.IsNotExist(err) {
		t.Fatalf("staging record should have been removed, got %v", err)
	}
	for path, want := range map[string]string{
		notesPath:    "user-notes",
		hexNoRecPath: "unmarked-hex",
		mismatchPath: "different-file",
	} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("unrelated file %s modified or removed: %q, %v", path, got, err)
		}
	}
	if HasProvisionWipePending(vmDir) {
		t.Fatal("expected HasProvisionWipePending=false once recorded staged file is wiped")
	}

	// Relocation preflight (FinishPendingProvisionWipeInRoot) must abort when a
	// staged file has a recognized record whose (dev, ino) cannot be verified
	// (e.g. after a file-level backup restore).
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if wiped, ferr := FinishPendingProvisionWipeInRoot(root, vmDir); ferr == nil || wiped {
		t.Fatalf("expected FinishPendingProvisionWipeInRoot to abort on mismatched staging record, got wiped=%v err=%v", wiped, ferr)
	}
}

func TestUnixLockProvisionRootSerializesIndependentHandles(t *testing.T) {
	vmDir := t.TempDir()
	root1, err := os.OpenRoot(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root1.Close() }()
	root2, err := os.OpenRoot(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root2.Close() }()

	unlock1, err := lockProvisionRoot(root1)
	if err != nil {
		t.Fatalf("lockProvisionRoot(root1) failed: %v", err)
	}
	acquired2 := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		unlock2, lerr := lockProvisionRoot(root2)
		if lerr != nil {
			errCh <- lerr
			return
		}
		close(acquired2)
		unlock2()
	}()
	// Release root1; root2 must acquire cleanly afterwards.
	unlock1()
	select {
	case lerr := <-errCh:
		t.Fatalf("lockProvisionRoot(root2) failed: %v", lerr)
	case <-acquired2:
	}
}
