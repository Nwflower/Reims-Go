// Package handoff implements the frozen v1.5 §2.1 / §4.3 Wails-to-Agent
// cold-start admission gate: atomically freezing new VM starts/creates/resumes,
// draining in-flight operations, re-enumerating every driver without swallowing
// errors, verifying preflight journal cleanliness & independent survival,
// emitting a single-use Wails handoff proof, and rolling back both the proof,
// launched Agent, and freeze gate on any failure or cancellation before
// QuitWails commits.
package handoff

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

var (
	// ErrLaunchesFrozen indicates VM starts/creates/resumes are blocked because
	// a native-mode handoff or quit sequence is active.
	ErrLaunchesFrozen = errors.New("VM launches are frozen during native-mode handoff")
	// ErrDriverEnumerationUnknown indicates one or more drivers failed to
	// enumerate cleanly; v1.5 §2.1 strictly forbids handoff under unknown state.
	ErrDriverEnumerationUnknown = errors.New("cannot verify zero running VMs: driver enumeration failed")
	// ErrActiveVMExists indicates at least one VM is running, transitional, or
	// in an unverified state.
	ErrActiveVMExists = errors.New("native mode requires all VMs to be strictly stopped or suspended across all drivers")
	// ErrAgentLaunchUnconfirmed indicates reims-native-agent failed to launch or
	// did not acknowledge overlay-ready before Wails exit.
	ErrAgentLaunchUnconfirmed = errors.New("native-mode agent failed to confirm overlay ready")
	// ErrUnauthorizedLaunch indicates reims-native-agent run was invoked without
	// a valid single-use Wails handoff admission proof.
	ErrUnauthorizedLaunch = errors.New("unauthorized native-mode launch: missing or invalid Wails handoff proof")
)

// LaunchGate serializes in-flight VM start/create/resume operations against
// atomic native-mode handoff freeze-and-drain (mirroring Wails quit_flow.go).
type LaunchGate struct {
	mu       sync.Mutex
	frozen   bool
	inFlight sync.WaitGroup
}

// TryBeginStart reserves an in-flight VM start slot unless launches are frozen.
func (g *LaunchGate) TryBeginStart() (func(), error) {
	g.mu.Lock()
	if g.frozen {
		g.mu.Unlock()
		return nil, ErrLaunchesFrozen
	}
	g.inFlight.Add(1)
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() { g.inFlight.Done() })
	}, nil
}

// FreezeAndDrain atomically blocks new TryBeginStart calls, waits for every
// in-flight start/create to finish, and returns an unfreeze rollback callback.
func (g *LaunchGate) FreezeAndDrain() (func(), error) {
	g.mu.Lock()
	if g.frozen {
		g.mu.Unlock()
		return nil, ErrLaunchesFrozen
	}
	g.frozen = true
	g.mu.Unlock()
	g.inFlight.Wait()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.frozen = false
			g.mu.Unlock()
		})
	}, nil
}

// GateDeps supplies the concrete shell and host hooks required by ExecuteHandoff.
type GateDeps struct {
	// FreezeNewStarts (optional when using LaunchGate.ExecuteHandoff; defaults
	// to g.FreezeAndDrain) atomically rejects new VM starts/creates/resumes and
	// waits for all in-flight operations to settle.
	FreezeNewStarts func() (unfreeze func(), err error)
	// DataRoot (REQUIRED) is the Reims data root under which the single-use
	// handoff proof is atomically persisted for reims-native-agent.
	DataRoot string
	// WailsPID and WailsCreateTime100ns (REQUIRED) bind the handoff proof to
	// the exact handing-off Wails process so Agent can verify its exit.
	WailsPID             uint32
	WailsCreateTime100ns int64
	ProofTTL             time.Duration
	// Store (REQUIRED) verifies no unclosed prior native-mode journal or active lock exists.
	Store *journal.Store
	// ListAllVMs (REQUIRED) enumerates VMs across ALL registered drivers. Must return an
	// error whenever ANY driver fails to enumerate (never convert error -> empty).
	ListAllVMs func(ctx context.Context) ([]driver.VMListItem, error)
	// CheckIndependentSurvival (REQUIRED) verifies Broker/Watchdog/Agent can survive Wails exit.
	CheckIndependentSurvival func(ctx context.Context) error
	// LaunchAgentAndWaitOverlay (REQUIRED) launches detached reims-native-agent
	// passing proofPath and waits for its synchronous overlay-ready IPC confirmation.
	LaunchAgentAndWaitOverlay func(ctx context.Context, proofPath string) error
	// AbortLaunchedAgent rolls back/terminates a launched Agent if cancellation
	// or CommitWailsQuit failure occurs after LaunchAgentAndWaitOverlay succeeded.
	AbortLaunchedAgent func(ctx context.Context) error
	// CommitWailsQuit (REQUIRED) triggers final Wails process exit once handoff is committed.
	CommitWailsQuit func() error
}

// isInactiveVMState accepts ONLY explicit stopped/suspended states with
// confirmed non-running semantics; created/error/transitional/unknown states
// fail closed per v1.5 §2.1 (P1-7).
func isInactiveVMState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "stopped", "suspended":
		return true
	default:
		return false
	}
}

// ExecuteHandoff runs the atomic v1.5 §2.1 Wails -> Agent cold-start admission
// sequence bound to g. On any failure or cancellation before CommitWailsQuit
// succeeds, any unconsumed proof is removed, any launched Agent is rolled back,
// and unfreeze is always invoked so the shell returns to normal operation.
func (g *LaunchGate) ExecuteHandoff(ctx context.Context, deps GateDeps) error {
	if ctx == nil {
		ctx = context.Background()
	}
	freezeFn := deps.FreezeNewStarts
	if freezeFn == nil && g != nil {
		freezeFn = g.FreezeAndDrain
	}
	if freezeFn == nil || deps.Store == nil || deps.ListAllVMs == nil ||
		deps.CheckIndependentSurvival == nil || deps.LaunchAgentAndWaitOverlay == nil ||
		deps.AbortLaunchedAgent == nil || deps.CommitWailsQuit == nil {
		return errors.New("handoff GateDeps missing required safety callbacks or journal store")
	}

	unfreeze, err := freezeFn()
	if err != nil {
		return fmt.Errorf("freeze VM launches: %w", err)
	}
	committed := false
	agentAttempted := false
	proofPath := ""
	defer func() {
		if !committed {
			if proofPath != "" {
				_ = os.Remove(proofPath)
			}
			if agentAttempted {
				_ = deps.AbortLaunchedAgent(context.Background())
			}
			if unfreeze != nil {
				unfreeze()
			}
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	// 1. Reject handoff if any previous native-mode session is unclosed or locked.
	if err := deps.Store.CheckPreflightClean(); err != nil {
		return err
	}

	// 2. Re-enumerate ALL drivers AFTER launch freeze & in-flight drain.
	vms, err := deps.ListAllVMs(ctx)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDriverEnumerationUnknown, err)
	}
	for _, vm := range vms {
		if !isInactiveVMState(vm.State) {
			return fmt.Errorf("%w: %s/%s is %q", ErrActiveVMExists, vm.DriverID, vm.Name, vm.State)
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// 3. Confirm independent survival before spawning detached Agent / exiting Wails.
	if err := deps.CheckIndependentSurvival(ctx); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// 4. Emit single-use Wails handoff admission proof for Agent verification.
	proofPath, _, err = WriteHandoffProof(deps.DataRoot, deps.WailsPID, deps.WailsCreateTime100ns, deps.ProofTTL)
	if err != nil {
		return err
	}

	// 5. Launch detached Agent with proofPath and wait for synchronous overlay-ready ACK.
	// Mark agentAttempted BEFORE calling so even a mid-launch failure/timeout after
	// process spawn ALWAYS runs AbortLaunchedAgent (P0-3 / P1-7).
	agentAttempted = true
	if err := deps.LaunchAgentAndWaitOverlay(ctx, proofPath); err != nil {
		return fmt.Errorf("%w: %v", ErrAgentLaunchUnconfirmed, err)
	}

	// Re-check cancellation right before committing Wails exit (P1-7).
	if err := ctx.Err(); err != nil {
		return err
	}

	// 6. Commit handoff and request Wails exit.
	if err := deps.CommitWailsQuit(); err != nil {
		return err
	}
	committed = true
	return nil
}
