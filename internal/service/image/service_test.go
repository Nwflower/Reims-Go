package image

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
)

func TestCoordinatorDeduplicatesAndQueues(t *testing.T) {
	var coord Coordinator[string]

	run1, id1, owned1 := coord.ReserveOrFind("offline", "15.4", "installer-download", func(phase string) string {
		if phase != PhaseDownloading {
			t.Fatalf("first download phase = %q, want %q", phase, PhaseDownloading)
		}
		return "task-1"
	})
	if !owned1 || id1 != "task-1" {
		t.Fatalf("first ReserveOrFind = (%v, %q, %v)", run1, id1, owned1)
	}
	if !coord.HasActive("OFFLINE", " 15.4 ") {
		t.Fatal("expected HasActive to normalize key")
	}

	// Joining the same key reuses run1 without calling startTask.
	runDup, idDup, ownedDup := coord.ReserveOrFind("offline", "15.4", "vm-create", func(string) string {
		t.Fatal("startTask should not run when joining existing download")
		return "unused"
	})
	if ownedDup || runDup != run1 || idDup != "task-1" {
		t.Fatalf("duplicate ReserveOrFind = (%v, %q, %v)", runDup, idDup, ownedDup)
	}

	// Second distinct key starts queued while run1 is active.
	run2, _, owned2 := coord.ReserveOrFind("online", "", "vm-create", func(phase string) string {
		if phase != PhaseQueued {
			t.Fatalf("second download phase = %q, want %q", phase, PhaseQueued)
		}
		return "task-2"
	})
	if !owned2 {
		t.Fatal("expected second distinct download to be owned")
	}
	if DownloadKey("online", "") != "online:latest" {
		t.Fatalf("DownloadKey(online, empty) = %q", DownloadKey("online", ""))
	}

	var gotUpdates []host.Update
	phase, last, unsub := run1.Subscribe(func(u host.Update) { gotUpdates = append(gotUpdates, u) })
	if phase != PhaseDownloading || last != nil {
		t.Fatalf("initial subscribe = (%q, %v)", phase, last)
	}
	run1.Publish(host.Update{Kind: host.KindProgress, Done: 50, Total: 100})
	unsub()
	if len(gotUpdates) != 1 || gotUpdates[0].Done != 50 {
		t.Fatalf("expected published progress update, got %v", gotUpdates)
	}

	coord.Complete(run1, "/tmp/img.dmg", nil)
	coord.Complete(run2, "", nil)
	if coord.HasActive("offline", "15.4") {
		t.Fatal("completed download should not remain active")
	}
	if run1.Result() != "/tmp/img.dmg" || run1.Err() != nil {
		t.Fatalf("run1 terminal state = (%q, %v)", run1.Result(), run1.Err())
	}
}

func TestHasCompleteCached(t *testing.T) {
	items := []CachedItem{
		{Kind: "offline", Version: "15.4", Partial: true},
		{Kind: "offline", Version: "15.5", Partial: false},
		{Kind: "online", Title: "macOS Sequoia", Partial: false},
	}
	if HasCompleteCached(items, "offline", "15.4") {
		t.Fatal("partial offline image must not count as complete")
	}
	if !HasCompleteCached(items, "offline", "15.5") {
		t.Fatal("expected complete offline 15.5 to match")
	}
	if !HasCompleteCached(items, "online", "sequoia") {
		t.Fatal("expected online title macOS Sequoia to match sequoia")
	}
	if HasCompleteCached(items, "online", "latest") {
		t.Fatal("online latest must not match arbitrary cached title")
	}
}

func TestRevealARMImageValidatesTarget(t *testing.T) {
	if err := RevealARMImage(""); err == nil {
		t.Fatal("expected error for empty data root")
	}
	root := t.TempDir()
	if err := RevealARMImage(root); err == nil {
		t.Fatal("expected error when ARM image is missing")
	}
	path := armImagePath(filepath.Join(root, "images"))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RevealARMImage(root); err == nil {
		t.Fatal("expected error for truncated ARM image")
	}
}
