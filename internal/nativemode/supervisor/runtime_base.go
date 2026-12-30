package supervisor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/host/window"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// LaunchRequest binds the child to its WAL before the control handshake.
type LaunchRequest struct {
	OnSpawned func(pid uint32, createTime100ns int64) error
}

// PublishSpawn covers launchers without suspended creation. No control-plane
// waiter owns the child yet, so reap it synchronously on publication failure.
func (r LaunchRequest) PublishSpawn(p interface {
	Kill() error
	Wait() (int, error)
}, pid uint32, ct int64) error {
	if r.OnSpawned == nil {
		return nil
	}
	if err := r.OnSpawned(pid, ct); err != nil {
		killErr := p.Kill()
		_, waitErr := p.Wait()
		return errors.Join(err, killErr, waitErr)
	}
	return nil
}

// CreateTimeProvider is optionally implemented by spawned process handles that
// captured their exact Windows FILETIME creation timestamp before resuming.
type CreateTimeProvider interface {
	CreateTime100ns() int64
}

// OSProcessAliveFunc checks whether (pid, createTime100ns) is still alive at
// the OS level; errors MUST fail closed.
type OSProcessAliveFunc func(pid uint32, createTime100ns int64) (bool, error)

// ResolveSpawnedIdentity extracts (pid, createTime100ns) from a newly spawned
// process, preferring a pre-resume CreateTimeProvider when available.
func ResolveSpawnedIdentity(rawPID int, proc any) (uint32, int64) {
	pid := uint32(0)
	if rawPID > 0 {
		pid = uint32(rawPID)
	}
	var ct int64
	if prov, ok := proc.(CreateTimeProvider); ok {
		ct = prov.CreateTime100ns()
	}
	if ct == 0 && pid > 0 {
		if t, ok := journal.ProcessCreateTime100ns(pid); ok {
			ct = t
		}
	}
	return pid, ct
}

// RuntimeSession tracks one launched VM process's generation, OS identity, and
// exit state across both reims-vmm and QEMU native-mode adapters.
type RuntimeSession struct {
	Gen             uint64
	PID             uint32
	CreateTime100ns int64
	ExitDone        chan struct{}

	exitOnce sync.Once
	exitMu   sync.Mutex
	exited   bool
	exitCode int
	exitErr  error
}

// NewRuntimeSession constructs a RuntimeSession bound to (gen, pid, ct).
func NewRuntimeSession(gen uint64, pid uint32, createTime100ns int64) *RuntimeSession {
	return &RuntimeSession{
		Gen:             gen,
		PID:             pid,
		CreateTime100ns: createTime100ns,
		ExitDone:        make(chan struct{}),
	}
}

// MarkExited records the process exit status at most once and closes ExitDone.
func (s *RuntimeSession) MarkExited(code int, err error) {
	s.exitOnce.Do(func() {
		s.exitMu.Lock()
		s.exited = true
		s.exitCode = code
		s.exitErr = err
		s.exitMu.Unlock()
		close(s.ExitDone)
	})
}

// IsExited reports whether the process has terminated.
func (s *RuntimeSession) IsExited() bool {
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exited
}

// ExitResult returns the recorded exit code, error, and exited flag.
func (s *RuntimeSession) ExitResult() (int, error, bool) {
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exitCode, s.exitErr, s.exited
}

// EmitPromptReliable delivers a critical lifecycle event (vmm_exited,
// control_disconnected) without dropping when sink is temporarily full,
// unblocking only when closedCh closes.
func EmitPromptReliable(sink chan<- PromptEvent, closedCh <-chan struct{}, ev PromptEvent) {
	if sink == nil {
		return
	}
	go func() {
		select {
		case sink <- ev:
		case <-closedCh:
		}
	}()
}

// WaitGracefulSessionExit waits strictly on s.ExitDone bounded by timeout and
// ctx without re-sending any shutdown command.
func WaitGracefulSessionExit(ctx context.Context, s *RuntimeSession, timeout time.Duration) (RuntimeExitEvent, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.ExitDone:
		code, wErr, _ := s.ExitResult()
		return RuntimeExitEvent{SessionGen: s.Gen, ExitCode: code, Err: wErr}, nil
	case <-ctx.Done():
		return RuntimeExitEvent{}, ctx.Err()
	case <-timer.C:
		return RuntimeExitEvent{}, driver.ErrGracefulShutdownTimeout
	}
}

// VerifySessionStopped confirms BOTH that s.IsExited() is true AND that the OS
// no longer reports (PID, CreateTime100ns) alive. Unknown PID (0) or any OS
// query error fails closed.
func VerifySessionStopped(s *RuntimeSession, aliveFn OSProcessAliveFunc) (bool, error) {
	if !s.IsExited() {
		return false, nil
	}
	if s.PID == 0 {
		return false, fmt.Errorf("%w: VMM PID is unknown (0)", ErrVMMExitUnconfirmed)
	}
	if aliveFn == nil {
		aliveFn = journal.ProcessAliveCheck
	}
	alive, err := aliveFn(s.PID, s.CreateTime100ns)
	if err != nil {
		return false, err
	}
	return !alive, nil
}

// WaitAndVerifySessionExit waits for s.ExitDone and then enforces fail-closed
// OS-level exit confirmation via VerifySessionStopped.
func WaitAndVerifySessionExit(ctx context.Context, s *RuntimeSession, aliveFn OSProcessAliveFunc) (RuntimeExitEvent, error) {
	select {
	case <-s.ExitDone:
	case <-ctx.Done():
		return RuntimeExitEvent{}, ctx.Err()
	}
	stopped, vErr := VerifySessionStopped(s, aliveFn)
	if vErr != nil {
		return RuntimeExitEvent{}, fmt.Errorf("verify runtime OS exit: %w", vErr)
	}
	if !stopped {
		return RuntimeExitEvent{}, ErrVMMExitUnconfirmed
	}
	code, wErr, _ := s.ExitResult()
	return RuntimeExitEvent{SessionGen: s.Gen, ExitCode: code, Err: wErr}, nil
}

// RuntimeAdapterBase provides shared generation-scoped session tracking,
// timeout normalization, and fail-closed exit/focus methods for concrete
// RuntimeAdapter implementations (reims-vmm and QEMU).
type RuntimeAdapterBase struct {
	ReadyTimeout         time.Duration
	FirstFrameTimeout    time.Duration
	ACPIShutdownTimeout  time.Duration
	ForceShutdownTimeout time.Duration
	VerifyOSProcessAlive OSProcessAliveFunc

	mu      sync.Mutex
	current *RuntimeSession
}

// NewRuntimeAdapterBase normalizes timeout defaults and OS liveness checker.
func NewRuntimeAdapterBase(ready, firstFrame, acpi, force time.Duration, defReady, defFirstFrame, defACPI, defForce time.Duration, aliveFn OSProcessAliveFunc) *RuntimeAdapterBase {
	if ready <= 0 {
		ready = defReady
	}
	if firstFrame <= 0 {
		firstFrame = defFirstFrame
	}
	if acpi <= 0 {
		acpi = defACPI
	}
	if force <= 0 {
		force = defForce
	}
	if aliveFn == nil {
		aliveFn = journal.ProcessAliveCheck
	}
	return &RuntimeAdapterBase{
		ReadyTimeout:         ready,
		FirstFrameTimeout:    firstFrame,
		ACPIShutdownTimeout:  acpi,
		ForceShutdownTimeout: force,
		VerifyOSProcessAlive: aliveFn,
	}
}

// SetCurrentSession replaces the active RuntimeSession.
func (b *RuntimeAdapterBase) SetCurrentSession(s *RuntimeSession) {
	b.mu.Lock()
	b.current = s
	b.mu.Unlock()
}

// LookupSession validates that gen is non-zero and matches the active session.
func (b *RuntimeAdapterBase) LookupSession(gen uint64) (*RuntimeSession, error) {
	if gen == 0 {
		return nil, driver.ErrSessionGenerationMismatch
	}
	b.mu.Lock()
	cur := b.current
	b.mu.Unlock()
	if cur == nil || cur.Gen != gen {
		return nil, driver.ErrSessionGenerationMismatch
	}
	return cur, nil
}

// WaitGracefulExit waits for an already-sent graceful shutdown without re-sending.
func (b *RuntimeAdapterBase) WaitGracefulExit(ctx context.Context, sessionGen uint64) (RuntimeExitEvent, error) {
	s, err := b.LookupSession(sessionGen)
	if err != nil {
		return RuntimeExitEvent{}, err
	}
	return WaitGracefulSessionExit(ctx, s, b.ACPIShutdownTimeout)
}

// WaitExit waits for process termination and enforces fail-closed OS exit confirmation.
func (b *RuntimeAdapterBase) WaitExit(ctx context.Context, sessionGen uint64) (RuntimeExitEvent, error) {
	s, err := b.LookupSession(sessionGen)
	if err != nil {
		return RuntimeExitEvent{}, err
	}
	return WaitAndVerifySessionExit(ctx, s, b.VerifyOSProcessAlive)
}

// VerifyStopped confirms BOTH process exit AND OS-level identity absence.
func (b *RuntimeAdapterBase) VerifyStopped(_ context.Context, sessionGen uint64) (bool, error) {
	s, err := b.LookupSession(sessionGen)
	if err != nil {
		return false, err
	}
	return VerifySessionStopped(s, b.VerifyOSProcessAlive)
}

// FocusGuest verifies session generation and process creation time before focusing.
func (b *RuntimeAdapterBase) FocusGuest(_ context.Context, sessionGen uint64) error {
	s, err := b.LookupSession(sessionGen)
	if err != nil {
		return err
	}
	return FocusSessionWindow(s)
}

// FocusSessionWindow verifies process creation time before focusing the guest window.
func FocusSessionWindow(s *RuntimeSession) error {
	if s.PID == 0 || s.CreateTime100ns == 0 {
		return window.ErrDisplayWindowNotFound
	}
	if curCT, ok := window.ProcessCreateTime(s.PID); !ok || curCT != s.CreateTime100ns {
		return fmt.Errorf("guest pid %d identity mismatch", s.PID)
	}
	if !window.FocusProcessTreeWindow([]uint32{s.PID}) {
		return window.ErrDisplayWindowNotFound
	}
	return nil
}
