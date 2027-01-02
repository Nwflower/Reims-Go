package config

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

func assertFrozen(t *testing.T, root string) {
	t.Helper()
	if release, err := AcquireVMMutation(root, "competitor"); !errors.Is(err, ErrVMAdmissionFrozen) {
		if release != nil {
			release()
		}
		t.Fatalf("expected frozen, got %v", err)
	}
}

func TestConcurrentWritersAndLocationLocks(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	location, err := LockForUse(i18n.ZhCN)
	if err != nil {
		t.Fatal(err)
	}
	location = sync.OnceFunc(location)
	defer location()
	var group sync.WaitGroup
	for range 12 {
		group.Go(func() {
			release, err := AcquireVMMutation(root, "worker")
			if err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(release)
		})
	}
	group.Wait()
	if release, err := TryFreezeVMAdmission(root, "update"); !errors.Is(err, ErrVMAdmissionFrozen) {
		if release != nil {
			release()
		}
		t.Fatal(err)
	}
	if release, err := LockForMigration(i18n.ZhCN); err == nil {
		release()
		t.Fatal("location reader was bypassed")
	}
	location()
	move, err := LockForMigration(i18n.ZhCN)
	if err != nil {
		t.Fatalf("admission changed location lock: %v", err)
	}
	move()
}

func TestAdmissionLeaseIdentity(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, freezeMarker)
	id, err := processid.Current()
	if err != nil {
		t.Fatal(err)
	}
	write := func() {
		if err := atomicfile.WriteJSON(path, freezeLease{id, "owner"}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	assertFrozen(t, root)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	kill := admissionChild(t, root, "freeze")
	kill()
	agent, err := journal.NewStore(root).TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer agent.Release()
	assertFrozen(t, root)
	agent.Release()
	release, err := AcquireVMMutation(root, "after reuse")
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale lease survived", err)
	}
	if err := os.WriteFile(path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	assertFrozen(t, root)
}

func TestFreezeMarkerCleanup(t *testing.T) {
	n := 0
	if err := removeLease("marker", func(string) error {
		n++
		if n < 3 {
			return os.ErrPermission
		}
		return nil
	}); err != nil || n != 3 {
		t.Fatalf("attempts=%d err=%v", n, err)
	}
	root := t.TempDir()
	thaw, err := FreezeVMAdmission(t.Context(), root, "cleanup")
	if err != nil {
		t.Fatal(err)
	}
	defer thaw()
	path := filepath.Join(root, freezeMarker)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "busy"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := thaw(); err == nil || thaw() != err {
		t.Fatal("persistent marker failure lost", err)
	}
}

func TestVMAdmissionChild(t *testing.T) {
	root := os.Getenv("REIMS_TEST_ADMISSION_ROOT")
	if root == "" {
		return
	}
	var release func()
	var err error
	if os.Getenv("REIMS_TEST_ADMISSION_MODE") == "freeze" {
		var thaw func() error
		thaw, err = FreezeVMAdmission(t.Context(), root, "child")
		release = func() {
			if err := thaw(); err != nil {
				t.Error(err)
			}
		}
	} else {
		release, err = AcquireVMMutation(root, "child")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	fmt.Println("ready")
	_, _ = bufio.NewReader(os.Stdin).ReadByte()
}

func admissionChild(t *testing.T, root, mode string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestVMAdmissionChild$")
	cmd.Env = append(os.Environ(), "REIMS_TEST_ADMISSION_ROOT="+root, "REIMS_TEST_ADMISSION_MODE="+mode)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pipe.Close() })
	reader, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	t.Cleanup(kill)
	scanner := bufio.NewScanner(reader)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatalf("admission child failed %q: %v", scanner.Text(), scanner.Err())
	}
	return kill
}

func TestFreezeDrainsCrossProcessAndBlocksNewWriters(t *testing.T) {
	root := t.TempDir()
	local, err := AcquireVMMutation(root, "local")
	if err != nil {
		t.Fatal(err)
	}
	defer local()
	kill := admissionChild(t, root, "writer")
	type result struct {
		release func() error
		err     error
	}
	done := make(chan result, 1)
	go func() { release, err := FreezeVMAdmission(t.Context(), root, "native"); done <- result{release, err} }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		// Poll until the gate closes while both shared admissions are held.
		time.Sleep(10 * time.Millisecond)
		release, err := AcquireVMMutation(root, "late")
		if errors.Is(err, ErrVMAdmissionFrozen) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		release()
		if time.Now().After(deadline) {
			t.Fatal("new writers were not excluded")
		}
	}
	local()
	select {
	case got := <-done:
		t.Fatalf("did not drain child: %v", got.err)
	case <-time.After(50 * time.Millisecond):
	}
	kill()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer got.release()
		assertFrozen(t, root)
		if _, err := FreezeVMAdmission(t.Context(), root, "other"); !errors.Is(err, ErrVMAdmissionFrozen) {
			t.Fatal(err)
		}
		got.release()
		release, err := AcquireVMMutation(root, "thawed")
		if err != nil {
			t.Fatal(err)
		}
		release()
	case <-time.After(5 * time.Second):
		t.Fatal("freeze failed to finish")
	}
}

func TestCrashReapsFrozenLease(t *testing.T) {
	root := t.TempDir()
	kill := admissionChild(t, root, "freeze")
	assertFrozen(t, root)
	kill()
	path := filepath.Join(root, freezeMarker)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("missing crash fixture: %v", err)
	}
	release, err := AcquireVMMutation(root, "recovery")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dead owner not removed", err)
	}
}

func TestNativeGuardWithoutMarker(t *testing.T) {
	root := t.TempDir()
	store := journal.NewStore(root)
	for _, acquire := range []func() (*journal.LockHandle, error){store.TryAcquireSessionLock, store.TryAcquireRecoveryLock} {
		lock, err := acquire()
		if err != nil {
			t.Fatal(err)
		}
		assertFrozen(t, root)
		lock.Release()
	}
	if err := store.Save(&journal.SessionJournal{State: journal.StateOverlayUp}); err != nil {
		t.Fatal(err)
	}
	assertFrozen(t, root)
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	release, err := AcquireVMMutation(root, "normal")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if lock, err := store.TryAcquireSessionLock(); !errors.Is(err, journal.ErrSessionActive) {
		lock.Release()
		t.Fatal(err)
	}
	release()
	if err := store.CheckPreflightClean(); err != nil {
		t.Fatal(err)
	}
}

func TestFreezeCancellationAndWriterPressure(t *testing.T) {
	root := t.TempDir()
	write, err := AcquireVMMutation(root, "held")
	if err != nil {
		t.Fatal(err)
	}
	defer write()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := FreezeVMAdmission(ctx, root, "cancel"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, freezeMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("intent survived cancellation", err)
	}
	write()
	var workers sync.WaitGroup
	stop, finish := context.WithCancel(t.Context())
	defer func() { finish(); workers.Wait() }()
	ready := make(chan struct{}, 8)
	for range 8 {
		workers.Go(func() {
			started := false
			for stop.Err() == nil {
				release, err := AcquireVMMutation(root, "stream")
				if errors.Is(err, ErrVMAdmissionFrozen) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				if !started {
					ready <- struct{}{}
					started = true
				}
				release()
			}
		})
	}
	limit, done := context.WithTimeout(t.Context(), 5*time.Second)
	defer done()
	for range 8 {
		select {
		case <-ready:
		case <-limit.Done():
			t.Fatal(limit.Err())
		}
	}
	unfreeze, err := FreezeVMAdmission(limit, root, "native")
	if err != nil {
		t.Fatal(err)
	}
	defer unfreeze()
	assertFrozen(t, root)
	finish()
	workers.Wait()
}
