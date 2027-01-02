package handoff

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

func testWailsIdentity() (uint32, int64) {
	pid := uint32(os.Getpid())
	ct, _ := journal.ProcessCreateTime100ns(pid)
	if ct <= 0 {
		ct = 123456789
	}
	return pid, ct
}

func TestLaunchGateConcurrentDrainAndRollbackOnActiveVM(t *testing.T) {
	gate := &LaunchGate{}
	root := t.TempDir()
	store := journal.NewStore(root)
	pid, ct := testWailsIdentity()

	releaseStart, err := gate.TryBeginStart()
	if err != nil {
		t.Fatalf("TryBeginStart: %v", err)
	}
	var vmState atomic.Value
	vmState.Store("stopped")

	handoffErr := make(chan error, 1)
	go func() {
		handoffErr <- gate.ExecuteHandoff(context.Background(), GateDeps{
			DataRoot:             root,
			WailsPID:             pid,
			WailsCreateTime100ns: ct,
			Store:                store,
			ListAllVMs: func(context.Context) ([]driver.VMListItem, error) {
				return []driver.VMListItem{
					{DriverID: "reims.driver.linux-fyrun", Name: "raced-vm", State: vmState.Load().(string)},
				}, nil
			},
			CheckIndependentSurvival: func(context.Context) error { return nil },
			LaunchAgentAndWaitOverlay: func(context.Context, string) error {
				t.Error("must NEVER launch agent when in-flight start produced a running VM")
				return nil
			},
			AbortLaunchedAgent: func(context.Context) error { return nil },
			CommitWailsQuit:    func() error { return nil },
		})
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		relProbe, sErr := gate.TryBeginStart()
		if errors.Is(sErr, ErrLaunchesFrozen) {
			break
		}
		if relProbe != nil {
			relProbe()
		}
		time.Sleep(5 * time.Millisecond)
	}
	if relCheck, sErr := gate.TryBeginStart(); !errors.Is(sErr, ErrLaunchesFrozen) {
		if relCheck != nil {
			relCheck()
		}
		t.Fatalf("new start during handoff = %v, want ErrLaunchesFrozen", sErr)
	}

	vmState.Store("running")
	releaseStart()

	if err := <-handoffErr; !errors.Is(err, ErrActiveVMExists) {
		t.Fatalf("ExecuteHandoff after raced start = %v, want ErrActiveVMExists", err)
	}
	rel2, err := gate.TryBeginStart()
	if err != nil {
		t.Fatalf("TryBeginStart after handoff rollback failed: %v", err)
	}
	rel2()
}

func TestExecuteHandoffFailClosedChecksAndCancelRollback(t *testing.T) {
	gate := &LaunchGate{}
	root := t.TempDir()
	store := journal.NewStore(root)
	pid, ct := testWailsIdentity()

	// 1. Missing mandatory Store or CheckIndependentSurvival MUST fail closed!
	if err := gate.ExecuteHandoff(context.Background(), GateDeps{
		DataRoot:                  root,
		WailsPID:                  pid,
		WailsCreateTime100ns:      ct,
		ListAllVMs:                func(context.Context) ([]driver.VMListItem, error) { return nil, nil },
		LaunchAgentAndWaitOverlay: func(context.Context, string) error { return nil },
		CommitWailsQuit:           func() error { return nil },
	}); err == nil {
		t.Fatal("expected error when Store and CheckIndependentSurvival are nil")
	}

	// 2. Driver enumeration error MUST fail closed AND unfreeze!
	unfrozen := false
	err := gate.ExecuteHandoff(context.Background(), GateDeps{
		FreezeNewStarts:           func() (func(), error) { return func() { unfrozen = true }, nil },
		DataRoot:                  root,
		WailsPID:                  pid,
		WailsCreateTime100ns:      ct,
		Store:                     store,
		CheckIndependentSurvival:  func(context.Context) error { return nil },
		ListAllVMs:                func(context.Context) ([]driver.VMListItem, error) { return nil, errors.New("sidecar rpc disconnected") },
		LaunchAgentAndWaitOverlay: func(context.Context, string) error { t.Fatal("must not launch"); return nil },
		AbortLaunchedAgent:        func(context.Context) error { return nil },
		CommitWailsQuit:           func() error { t.Fatal("must not quit"); return nil },
	})
	if !errors.Is(err, ErrDriverEnumerationUnknown) || !unfrozen {
		t.Fatalf("enumeration error = (%v, unfrozen=%v)", err, unfrozen)
	}

	// 3. "created", "error", "driver_unavailable", "starting" MUST ALL fail closed!
	for _, unsafeState := range []string{"created", "error", "driver_unavailable", "starting"} {
		unfrozen = false
		err = gate.ExecuteHandoff(context.Background(), GateDeps{
			FreezeNewStarts:          func() (func(), error) { return func() { unfrozen = true }, nil },
			DataRoot:                 root,
			WailsPID:                 pid,
			WailsCreateTime100ns:     ct,
			Store:                    store,
			CheckIndependentSurvival: func(context.Context) error { return nil },
			ListAllVMs: func(context.Context) ([]driver.VMListItem, error) {
				return []driver.VMListItem{{DriverID: "d", Name: "vm", State: unsafeState}}, nil
			},
			LaunchAgentAndWaitOverlay: func(context.Context, string) error { return nil },
			AbortLaunchedAgent:        func(context.Context) error { return nil },
			CommitWailsQuit:           func() error { return nil },
		})
		if !errors.Is(err, ErrActiveVMExists) || !unfrozen {
			t.Fatalf("unsafe state %q = (%v, unfrozen=%v), want (ErrActiveVMExists, true)", unsafeState, err, unfrozen)
		}
	}

	// 4. Context canceled AFTER LaunchAgentAndWaitOverlay MUST remove proof, abort Agent, and unfreeze!
	ctx, cancel := context.WithCancel(context.Background())
	unfrozen = false
	agentAborted := false
	var emittedProof string
	err = gate.ExecuteHandoff(ctx, GateDeps{
		FreezeNewStarts:          func() (func(), error) { return func() { unfrozen = true }, nil },
		DataRoot:                 root,
		WailsPID:                 pid,
		WailsCreateTime100ns:     ct,
		Store:                    store,
		CheckIndependentSurvival: func(context.Context) error { return nil },
		ListAllVMs:               func(context.Context) ([]driver.VMListItem, error) { return nil, nil },
		LaunchAgentAndWaitOverlay: func(_ context.Context, proofPath string) error {
			emittedProof = proofPath
			cancel()
			return nil
		},
		AbortLaunchedAgent: func(context.Context) error {
			agentAborted = true
			return nil
		},
		CommitWailsQuit: func() error {
			t.Fatal("CommitWailsQuit must NOT run after cancel")
			return nil
		},
	})
	if !errors.Is(err, context.Canceled) || !agentAborted || !unfrozen {
		t.Fatalf("cancel after overlay ACK = (err=%v, agentAborted=%v, unfrozen=%v)", err, agentAborted, unfrozen)
	}
	if _, sErr := os.Stat(emittedProof); !os.IsNotExist(sErr) {
		t.Fatalf("aborted handoff left proof file behind: %s", emittedProof)
	}

	// 4b. Failure INSIDE LaunchAgentAndWaitOverlay (e.g. overlay ACK timeout after spawn)
	// MUST still invoke AbortLaunchedAgent, delete proof, and unfreeze (P0-3 / P1-7)!
	unfrozen = false
	agentAborted = false
	emittedProof = ""
	err = gate.ExecuteHandoff(context.Background(), GateDeps{
		FreezeNewStarts:          func() (func(), error) { return func() { unfrozen = true }, nil },
		DataRoot:                 root,
		WailsPID:                 pid,
		WailsCreateTime100ns:     ct,
		Store:                    store,
		CheckIndependentSurvival: func(context.Context) error { return nil },
		ListAllVMs:               func(context.Context) ([]driver.VMListItem, error) { return nil, nil },
		LaunchAgentAndWaitOverlay: func(_ context.Context, proofPath string) error {
			emittedProof = proofPath
			return errors.New("overlay ACK timed out after agent spawn")
		},
		AbortLaunchedAgent: func(context.Context) error {
			agentAborted = true
			return nil
		},
		CommitWailsQuit: func() error {
			t.Fatal("CommitWailsQuit must NOT run when LaunchAgentAndWaitOverlay fails")
			return nil
		},
	})
	if !errors.Is(err, ErrAgentLaunchUnconfirmed) || !agentAborted || !unfrozen {
		t.Fatalf("failed overlay ACK = (err=%v, agentAborted=%v, unfrozen=%v)", err, agentAborted, unfrozen)
	}
	if _, sErr := os.Stat(emittedProof); !os.IsNotExist(sErr) {
		t.Fatalf("failed overlay ACK left proof file behind: %s", emittedProof)
	}

	// 5. Clean handoff emits a valid single-use proof, launches agent, and commits quit!
	unfrozen = false
	agentAborted = false
	emittedProof = ""
	err = gate.ExecuteHandoff(context.Background(), GateDeps{
		FreezeNewStarts:      func() (func(), error) { return func() { unfrozen = true }, nil },
		DataRoot:             root,
		WailsPID:             pid,
		WailsCreateTime100ns: ct,
		Store:                store,
		ListAllVMs: func(context.Context) ([]driver.VMListItem, error) {
			return []driver.VMListItem{
				{DriverID: "reims.driver.linux-fyrun", Name: "vm-a", State: "stopped"},
				{DriverID: "reims.driver.linux-fyrun", Name: "vm-b", State: "suspended"},
			}, nil
		},
		CheckIndependentSurvival: func(context.Context) error { return nil },
		LaunchAgentAndWaitOverlay: func(_ context.Context, proofPath string) error {
			emittedProof = proofPath
			return nil
		},
		AbortLaunchedAgent: func(context.Context) error {
			agentAborted = true
			return nil
		},
		CommitWailsQuit: func() error { return nil },
	})
	if err != nil || unfrozen || agentAborted {
		t.Fatalf("clean handoff = (err=%v, unfrozen=%v, agentAborted=%v)", err, unfrozen, agentAborted)
	}
	got, err := ConsumeHandoffProof(emittedProof, root)
	if err != nil || got.WailsPID != pid {
		t.Fatalf("ConsumeHandoffProof = (%+v, %v), want pid=%d", got, err, pid)
	}
	if _, err := ConsumeHandoffProof(emittedProof, root); !errors.Is(err, ErrUnauthorizedLaunch) {
		t.Fatalf("replayed proof err = %v, want ErrUnauthorizedLaunch", err)
	}
}
