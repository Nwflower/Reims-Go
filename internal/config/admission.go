package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

var ErrVMAdmissionFrozen = errors.New("VM admission frozen")

const (
	admissionGate = ".vm-freeze.lock"
	admissionLock = ".vm-admission.lock"
	freezeMarker  = ".vm-freeze.marker"
)

type freezeLease struct {
	processid.Identity
	Owner string `json:"owner"`
}

// Only freezers and stale-lease cleanup take the gate. Ordinary writers
// cannot starve it. The separate admission file drains writers that crossed
// the gate before freeze intent was published. Never unlink either inode.
func admissionFile(root, name string, exclusive bool) (func(), error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("missing VM data root")
	}
	f, err := os.OpenFile(filepath.Join(root, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	try := filelock.TrySharedLock
	if exclusive {
		try = filelock.TryLock
	}
	return lockFile(f, try, ErrVMAdmissionFrozen)
}

// The caller owns the gate. Never unlink a replacement lease using a stale
// observation, and never treat an unreadable identity as a dead owner.
func reapLease(root string) error {
	path := filepath.Join(root, freezeMarker)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var lease freezeLease
	if err == nil {
		err = json.Unmarshal(data, &lease)
	}
	if err != nil {
		return errors.Join(ErrVMAdmissionFrozen, err)
	}
	alive, err := lease.Alive()
	if err != nil || alive {
		return errors.Join(ErrVMAdmissionFrozen, err)
	}
	if err := journal.NewStore(root).CheckPreflightClean(); err != nil {
		return errors.Join(ErrVMAdmissionFrozen, err)
	}
	return removeLease(path, os.Remove)
}

// Keep the gate through transient sharing failures, including virus scanner
// reads of a newly published lease. Always surface a persistent failure.
func removeLease(path string, remove func(string) error) error {
	var err error
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 10 * time.Millisecond)
		}
		err = remove(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	return fmt.Errorf("remove VM freeze marker %s: %w", path, err)
}

func checkIntent(root string) error {
	_, err := os.Lstat(filepath.Join(root, freezeMarker))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.Join(ErrVMAdmissionFrozen, err)
	}
	release, err := admissionFile(root, admissionGate, true)
	if err != nil {
		return err
	}
	defer release()
	return reapLease(root)
}

// CheckRootSwitch also covers a source that has already been relocated.
func CheckRootSwitch(root string) error {
	if root == "" {
		return nil
	}
	return checkIntent(root)
}

// HoldRootSwitch keeps the admission reader on each existing writable root
// until both the location pointer and the in-memory configuration are visible.
func HoldRootSwitch(source, target string) (func(), error) {
	var releases []func()
	release := func() {
		for _, f := range releases {
			f()
		}
	}
	for _, root := range []string{source, target} {
		if root == "" {
			continue
		}
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		leave, err := AcquireVMMutation(root, "data folder switch")
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, leave)
	}
	return release, nil
}

// Ordinary VM mutations share the journal lock files in the same order as
// CheckPreflightClean. Holding them through the operation excludes even an
// older agent that does not know about freeze markers. Recovery itself uses
// journal.Store directly and must never enter this ordinary write path.
func admitOrdinaryWriter(root string) (func(), error) {
	store := journal.NewStore(root)
	if err := os.MkdirAll(store.Dir(), 0700); err != nil {
		return nil, err
	}
	recovery, err := admissionFile(store.Dir(), "recovery.lock", false)
	if err != nil {
		return nil, err
	}
	session, err := admissionFile(store.Dir(), "session.lock", false)
	if err != nil {
		recovery()
		return nil, err
	}
	release := func() { session(); recovery() }
	j, _, err := store.Load()
	if err != nil || j.NeedsRecovery() {
		release()
		return nil, errors.Join(ErrVMAdmissionFrozen, err)
	}
	return release, nil
}

// AcquireVMMutation admits one ordinary VM operation under the caller's
// location lock. Check intent again under shared admission to close the race.
func AcquireVMMutation(root, owner string) (func(), error) {
	if err := checkIntent(root); err != nil {
		return nil, fmt.Errorf("%s: %w", owner, err)
	}
	release, err := admissionFile(root, admissionLock, false)
	if err != nil {
		return nil, err
	}
	if err := checkIntent(root); err != nil {
		release()
		return nil, err
	}
	leave, err := admitOrdinaryWriter(root)
	if err != nil {
		release()
		return nil, fmt.Errorf("%s: %w", owner, err)
	}
	return sync.OnceFunc(func() { leave(); release() }), nil
}

// FreezeVMAdmission publishes intent before waiting. Callers upgrading a
// shared admission must release it first and revalidate state after drain.
func FreezeVMAdmission(ctx context.Context, root, owner string) (func() error, error) {
	return freezeVMAdmission(ctx, root, owner, true)
}

func TryFreezeVMAdmission(root, owner string) (func() error, error) {
	return freezeVMAdmission(context.Background(), root, owner, false)
}

func freezeVMAdmission(ctx context.Context, root, owner string, drain bool) (func() error, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	gate, err := admissionFile(root, admissionGate, true)
	if err != nil {
		return nil, err
	}
	if err := reapLease(root); err != nil {
		gate()
		return nil, err
	}
	id, err := processid.Current()
	if err != nil {
		gate()
		return nil, err
	}
	path := filepath.Join(root, freezeMarker)
	if err := atomicfile.WriteJSON(path, freezeLease{id, owner}, 0600); err != nil {
		gate()
		return nil, err
	}
	release, err := admissionFile(root, admissionLock, true)
	if drain && errors.Is(err, ErrVMAdmissionFrozen) {
		release, err = filelock.Acquire(ctx, filepath.Join(root, admissionLock), 10*time.Millisecond)
	}
	unfreeze := sync.OnceValue(func() error {
		defer gate()
		if release != nil {
			release()
		}
		return removeLease(path, os.Remove)
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, errors.Join(err, unfreeze())
	}
	return unfreeze, nil
}
