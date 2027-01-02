package qmp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultMultifdChannels is the parallel I/O channel count used for
	// mapped-ram file snapshots on Windows.
	DefaultMultifdChannels = 8

	// UnlimitedMigrationBandwidth disables QEMU's default 128 MiB/s throttle
	// (RATE_LIMIT_DISABLED = 0 in migration/migration-stats.h) for paused
	// local snapshot writes.
	UnlimitedMigrationBandwidth = 0

	migratePollInterval = 100 * time.Millisecond
	migrateCmdTimeout   = 2 * time.Minute
	migrateTotalTimeout = 15 * time.Minute
)

// MigrateProgress carries the latest snapshot save/load progress from QMP
// `query-migrate`.
type MigrateProgress struct {
	Status      string `json:"status"`
	Transferred int64  `json:"transferred"`
	Remaining   int64  `json:"remaining"`
	Total       int64  `json:"total"`
	TotalTimeMs int64  `json:"total_time_ms"`
}

type migrateInfo struct {
	Status      string `json:"status"`
	ErrorDesc   string `json:"error-desc"`
	TotalTimeMs int64  `json:"total-time"`
	RAM         *struct {
		Transferred int64 `json:"transferred"`
		Remaining   int64 `json:"remaining"`
		Total       int64 `json:"total"`
	} `json:"ram"`
}

// VMStatus reports the execution state returned by QMP query-status.
type VMStatus struct {
	Running bool   `json:"running"`
	Status  string `json:"status"`
}

// ErrIncompleteSuspend marks a save that QEMU rejected, failed, or cancelled.
// The caller may remove its staging file once QEMU no longer writes to it.
var ErrIncompleteSuspend = errors.New("incomplete suspend snapshot")

// ErrResumeOutcomeUnknown means QEMU may already be running the restored VM.
var ErrResumeOutcomeUnknown = errors.New("resume outcome unknown after cont")

type migrationFailure struct {
	status string
	desc   string
}

func (e *migrationFailure) Error() string {
	if e.desc != "" {
		return fmt.Sprintf("migration %s: %s", e.status, e.desc)
	}
	return "migration " + e.status
}

// A timeout or a dropped connection can hide a completed migration.
type unknownSuspendOutcome struct {
	error
	migrationStarted bool
}

func (e *unknownSuspendOutcome) Unwrap() error { return e.error }

type unknownResumeOutcome struct{ error }

// A failed load may already have reached paused, but cont was never accepted.
type stoppedRestore struct{ error }

func (e *stoppedRestore) Unwrap() error { return e.error }

// VMEndpoint binds every connection, including a reconnect, to the original VM.
type VMEndpoint struct {
	Socket string
	Verify func(net.Conn) error
}

func (e VMEndpoint) dial(ctx context.Context, wait time.Duration) (*Conn, error) {
	return dialMigrateConnWithRetry(ctx, "unix", e.Socket, wait, e.Verify)
}

func (e *unknownResumeOutcome) Unwrap() error { return e.error }

type pausedRollbackNeeded struct{ error }

func (e *pausedRollbackNeeded) Unwrap() error { return e.error }

// SuspendToFile pauses a running Intel VM via QMP, writes a mapped-ram +
// multifd file snapshot to vmstatePath, waits for completion, and shuts down
// QEMU cleanly via `quit`.
// checkDrives sees the inserted images keyed by block device ID from the
// same query that supplies the paths to seal. It can refuse before stop.
//
// If migration fails before reaching completion while the VM is merely paused
// (not postmigrate), SuspendToFile attempts to resume the guest with `cont` so
// the running VM is not left frozen.
func SuspendToFile(ctx context.Context, target VMEndpoint, vmDir, vmstatePath string, onProgress func(MigrateProgress), checkDrives func(map[string]string) error, seal func([]string) error) error {
	if seal == nil {
		return errors.New("suspend snapshot requires a seal callback")
	}
	c, err := target.dial(ctx, 0)
	if err != nil {
		return err
	}
	defer c.Close()
	paths, err := c.attachedFiles(vmDir, checkDrives)
	if err != nil {
		return err
	}
	before, err := queryVMStatusContext(ctx, c)
	if err != nil {
		return err
	}
	wasRunning := before.Running
	sealSnapshot := func(*Conn) error { return seal(paths) }
	err = suspendFile(ctx, c, vmstatePath, wasRunning, onProgress, sealSnapshot)
	var unknown *unknownSuspendOutcome
	var rollback *pausedRollbackNeeded
	if !errors.As(err, &unknown) && !errors.As(err, &rollback) {
		return err
	}
	_ = c.Close()
	if rollback != nil {
		err = rollback.error
		if !wasRunning {
			return err
		}
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	fresh, dialErr := target.dial(cleanup, 3*time.Second)
	if dialErr != nil {
		return errors.Join(err, fmt.Errorf("reconnect QMP after suspend failure: %w", dialErr))
	}
	defer fresh.Close()
	if rollback != nil {
		if rollbackErr := tryResumePausedContext(cleanup, fresh); rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("resume paused VM: %w", rollbackErr))
		}
		return err
	}
	outcome, rollbackErr := reconcileSuspend(cleanup, fresh, wasRunning, unknown.migrationStarted)
	switch outcome {
	case suspendOutcomeIncomplete:
		incomplete := fmt.Errorf("%w: %w", ErrIncompleteSuspend, err)
		if rollbackErr != nil {
			return errors.Join(incomplete, fmt.Errorf("resume paused VM: %w", rollbackErr))
		}
		return incomplete
	case suspendOutcomeCompleted:
		return finishSuspend(ctx, fresh, sealSnapshot)
	}
	return err
}

func suspendFile(ctx context.Context, c *Conn, vmstatePath string, wasRunning bool, onProgress func(MigrateProgress), seal func(*Conn) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("pause VM before suspend: %w", err)
	}
	if err := c.ExecuteContext(ctx, "stop", nil, 30*time.Second); err != nil {
		var rejected *commandError
		if errors.As(err, &rejected) || isUnsentCommandErr(err) {
			return fmt.Errorf("pause VM before suspend: %w", err)
		}
		return &pausedRollbackNeeded{fmt.Errorf("pause VM before suspend: %w", err)}
	}
	st, err := queryVMStatusContext(ctx, c)
	if err != nil {
		return rollbackSuspendPreparation(ctx, c, wasRunning, fmt.Errorf("verify paused state: %w", err))
	}
	if st.Running {
		return fmt.Errorf("VM remained running after stop (status=%s)", st.Status)
	}

	directIO, err := configureMappedRAM(ctx, c, true)
	if err != nil {
		return rollbackSuspendPreparation(ctx, c, wasRunning, err)
	}

	args := map[string]any{
		"channels": fileChannels(vmstatePath),
	}
	err = runSuspendMigration(ctx, c, args, onProgress)
	if directIO && errors.Is(err, ErrIncompleteSuspend) && isDirectIOErr(err) {
		// Fall back to buffered file I/O if the target volume rejects Win32
		// direct I/O (e.g., compressed directory or unsupported filesystem).
		if st, stErr := queryVMStatusContext(ctx, c); stErr == nil && !st.Running && st.Status == "paused" {
			if disableErr := c.ExecuteContext(ctx, "migrate-set-parameters", map[string]any{"direct-io": false}, 15*time.Second); disableErr == nil {
				err = runSuspendMigration(ctx, c, args, onProgress)
			}
		}
	}
	if err != nil {
		if wasRunning && errors.Is(err, ErrIncompleteSuspend) {
			return resumeOrReconnect(ctx, c, err)
		}
		return err
	}
	return finishSuspend(ctx, c, seal)
}

func resumeOrReconnect(ctx context.Context, c *Conn, err error) error {
	if rollbackErr := tryResumePausedContext(ctx, c); rollbackErr != nil {
		var rejected *commandError
		if errors.As(rollbackErr, &rejected) {
			return errors.Join(err, fmt.Errorf("resume paused VM: %w", rollbackErr))
		}
		return &pausedRollbackNeeded{err}
	}
	return err
}

func rollbackSuspendPreparation(ctx context.Context, c *Conn, wasRunning bool, err error) error {
	var rejected *commandError
	if !errors.As(err, &rejected) {
		return &pausedRollbackNeeded{err}
	}
	if wasRunning {
		return resumeOrReconnect(ctx, c, err)
	}
	return err
}

func finishSuspend(ctx context.Context, c *Conn, seal func(*Conn) error) error {
	if seal != nil {
		if err := seal(c); err != nil {
			// The source still owns the session. Leave it paused and retain
			// the completed file if publishing the save failed.
			return fmt.Errorf("seal snapshot before exiting QEMU: %w", err)
		}
	}

	// Migration completed (RUN_STATE_POSTMIGRATE): never send `cont` here;
	// exit QEMU cleanly so the disk and WHPX partition close.
	quitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	// QEMU may close the QMP socket immediately upon receiving `quit`.
	if err := c.ExecuteContext(quitCtx, "quit", nil, 15*time.Second); err != nil && !isConnClosedErr(err) {
		return fmt.Errorf("quit QEMU after suspend: %w", err)
	}
	return nil
}

// ResumeFromFile connects to a QEMU process started with `-incoming defer`,
// loads the mapped-ram + multifd file snapshot from vmstatePath, waits for
// completion, and resumes execution with `cont`.
//
// On any error, vmstatePath is left untouched so the caller can retry.
func ResumeFromFile(ctx context.Context, target VMEndpoint, vmstatePath string, onProgress func(MigrateProgress), checkMedia func(*Conn) error) error {
	c, err := target.dial(ctx, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	if checkMedia != nil {
		if err := checkMedia(c); err != nil {
			return err
		}
	}
	err = resumeFromFileConn(ctx, c, vmstatePath, onProgress)
	var unknown *unknownResumeOutcome
	if !errors.As(err, &unknown) {
		return err
	}
	_ = c.Close()
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	fresh, dialErr := target.dial(probeCtx, 3*time.Second)
	if dialErr == nil {
		defer fresh.Close()
		if st, statusErr := queryVMStatusContext(probeCtx, fresh); statusErr == nil {
			if st.Running {
				return nil
			}
			if st.Status == "inmigrate" {
				return unknown.error
			}
		}
	}
	return fmt.Errorf("%w: %w", ErrResumeOutcomeUnknown, unknown.error)
}

func resumeFromFileConn(ctx context.Context, c *Conn, vmstatePath string, onProgress func(MigrateProgress)) error {
	// Keep direct-io disabled on incoming resume so OS read-ahead accelerates
	// sparse mapped-ram bitmap reads.
	if _, err := configureMappedRAM(ctx, c, false); err != nil {
		return err
	}
	args := map[string]any{
		"channels":      fileChannels(vmstatePath),
		"exit-on-error": false,
	}
	if err := c.ExecuteContext(ctx, "migrate-incoming", args, migrateCmdTimeout); err != nil {
		cause := fmt.Errorf("start snapshot restore: %w", err)
		var rejected *commandError
		if errors.As(err, &rejected) || isUnsentCommandErr(err) {
			return cause
		}
		return &stoppedRestore{cause}
	}
	if err := waitMigrateDone(ctx, c, onProgress); err != nil {
		return &stoppedRestore{fmt.Errorf("restore snapshot: %w", err)}
	}
	if err := ctx.Err(); err != nil {
		return &stoppedRestore{fmt.Errorf("resume VM execution after restore: %w", err)}
	}
	if err := c.ExecuteContext(ctx, "cont", nil, 30*time.Second); err != nil {
		var rejected *commandError
		if errors.As(err, &rejected) || isUnsentCommandErr(err) {
			return &stoppedRestore{fmt.Errorf("resume VM execution after restore: %w", err)}
		}
		return &unknownResumeOutcome{fmt.Errorf("resume VM execution after restore: %w", err)}
	}
	return nil
}

func (c *Conn) CheckIncoming(ctx context.Context) error {
	st, err := queryVMStatusContext(ctx, c)
	if err != nil {
		return err
	}
	if st.Running || st.Status != "inmigrate" {
		return fmt.Errorf("expected an incoming QEMU, got %q", st.Status)
	}
	return nil
}

// QuitIncomingVM uses one verified connection for the state checks and quit.
func QuitIncomingVM(ctx context.Context, target VMEndpoint, cause error) error {
	if errors.Is(cause, ErrResumeOutcomeUnknown) {
		return cause
	}
	c, err := target.dial(ctx, 3*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	status, err := queryVMStatusContext(ctx, c)
	if err != nil {
		return err
	}
	if !status.Running && status.Status == "inmigrate" {
		return quitVM(ctx, c)
	}
	var stopped *stoppedRestore
	if !status.Running && status.Status == "paused" && errors.As(cause, &stopped) {
		info, err := queryMigration(ctx, c, 2*time.Second)
		if err != nil {
			return err
		}
		if info.Status == "completed" {
			return quitVM(ctx, c)
		}
	}
	return fmt.Errorf("cannot clean up incoming QEMU in state %q", status.Status)
}

func quitVM(ctx context.Context, c *Conn) error {
	if err := c.ExecuteContext(ctx, "quit", nil, 10*time.Second); err != nil && !isConnClosedErr(err) {
		return err
	}
	return nil
}

func configureMappedRAM(ctx context.Context, c *Conn, enableDirectIO bool) (bool, error) {
	caps := map[string]any{
		"capabilities": []map[string]any{
			{"capability": "mapped-ram", "state": true},
			{"capability": "multifd", "state": true},
		},
	}
	if err := c.ExecuteContext(ctx, "migrate-set-capabilities", caps, 15*time.Second); err != nil {
		return false, fmt.Errorf("enable mapped-ram/multifd capabilities: %w", err)
	}
	params := map[string]any{
		"max-bandwidth":    UnlimitedMigrationBandwidth,
		"multifd-channels": DefaultMultifdChannels,
	}
	if err := c.ExecuteContext(ctx, "migrate-set-parameters", params, 15*time.Second); err != nil {
		return false, fmt.Errorf("set migration parameters: %w", err)
	}
	if !enableDirectIO {
		return false, nil
	}
	if err := c.ExecuteContext(ctx, "migrate-set-parameters", map[string]any{"direct-io": true}, 15*time.Second); err != nil {
		var rejected *commandError
		if errors.As(err, &rejected) {
			// Older QEMU builds without Win32 direct-io reject the parameter;
			// continue with buffered multifd I/O.
			return false, nil
		}
		return false, fmt.Errorf("enable direct-io migration parameter: %w", err)
	}
	return true, nil
}

func fileChannels(vmstatePath string) []map[string]any {
	return []map[string]any{
		{
			"channel-type": "main",
			"addr": map[string]any{
				"transport": "file",
				"filename":  filepath.Clean(vmstatePath),
				"offset":    0,
			},
		},
	}
}

// QueryStatusAt reads the VM's execution state at the given Unix socket.
func QueryStatusAt(ctx context.Context, socketPath string) (VMStatus, error) {
	deadline, _ := ctx.Deadline()
	c, err := dial(ctx, "unix", socketPath, deadline)
	if err != nil {
		return VMStatus{}, err
	}
	defer c.Close()
	return queryVMStatusContext(ctx, c)
}

func queryVMStatusContext(ctx context.Context, c *Conn) (VMStatus, error) {
	raw, err := c.QueryContext(ctx, "query-status", nil, 15*time.Second)
	if err != nil {
		return VMStatus{}, err
	}
	var st VMStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return VMStatus{}, fmt.Errorf("parse query-status: %w", err)
	}
	return st, nil
}

func tryResumePausedContext(ctx context.Context, c *Conn) error {
	st, err := queryVMStatusContext(ctx, c)
	if err != nil {
		return err
	}
	// Only resume when QEMU is still in ordinary paused state (never postmigrate).
	if !st.Running && st.Status == "paused" {
		return c.ExecuteContext(ctx, "cont", nil, 10*time.Second)
	}
	return nil
}

type suspendReconcileOutcome int

const (
	suspendOutcomeUnknown suspendReconcileOutcome = iota
	suspendOutcomeIncomplete
	suspendOutcomeCompleted
)

func reconcileSuspend(ctx context.Context, c *Conn, resumeIfPaused, migrationStarted bool) (suspendReconcileOutcome, error) {
	sawInProgress := false
	for ctx.Err() == nil {
		info, err := queryMigration(ctx, c, 2*time.Second)
		if err != nil {
			return suspendOutcomeUnknown, nil
		}
		switch info.Status {
		case "failed", "cancelled":
			if resumeIfPaused {
				return suspendOutcomeIncomplete, tryResumePausedContext(ctx, c)
			}
			return suspendOutcomeIncomplete, nil
		case "completed", "none", "":
			st, err := queryVMStatusContext(ctx, c)
			if err != nil {
				return suspendOutcomeUnknown, nil
			}
			if info.Status == "completed" {
				if !st.Running && st.Status == "postmigrate" {
					return suspendOutcomeCompleted, nil
				}
				if info.RAM != nil && !st.Running && (st.Status == "paused" || st.Status == "finish-migrate") {
					sleep(ctx, migratePollInterval)
					continue
				}
				// QEMU can report the previous incoming migration's completion.
				if info.RAM != nil || migrationStarted || sawInProgress {
					return suspendOutcomeUnknown, nil
				}
			}
			if st.Running {
				return suspendOutcomeIncomplete, nil
			}
			if st.Status == "paused" {
				if resumeIfPaused {
					return suspendOutcomeIncomplete, c.ExecuteContext(ctx, "cont", nil, 10*time.Second)
				}
				return suspendOutcomeIncomplete, nil
			}
			return suspendOutcomeUnknown, nil
		}
		if !sawInProgress {
			// Completion can race cancellation. Check the terminal status
			// even if QEMU rejects the cancel request.
			var rejected *commandError
			if err := c.ExecuteContext(ctx, "migrate_cancel", nil, 2*time.Second); err != nil && !errors.As(err, &rejected) {
				return suspendOutcomeUnknown, nil
			}
			sawInProgress = true
		}
		sleep(ctx, migratePollInterval)
	}
	return suspendOutcomeUnknown, nil
}

func queryMigration(ctx context.Context, c *Conn, timeout time.Duration) (migrateInfo, error) {
	var info migrateInfo
	raw, err := c.QueryContext(ctx, "query-migrate", nil, timeout)
	if err != nil {
		return info, err
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return info, fmt.Errorf("parse query-migrate: %w", err)
	}
	return info, nil
}

func waitMigrateDone(ctx context.Context, c *Conn, onProgress func(MigrateProgress)) error {
	deadline := time.Now().Add(migrateTotalTimeout)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			return errors.New("timed out waiting for migration to finish")
		}
		info, err := queryMigration(ctx, c, min(migrateCmdTimeout, rem))
		if err != nil {
			return err
		}
		prog := MigrateProgress{
			Status:      info.Status,
			TotalTimeMs: info.TotalTimeMs,
		}
		if info.RAM != nil {
			prog.Transferred = info.RAM.Transferred
			prog.Remaining = info.RAM.Remaining
			prog.Total = info.RAM.Total
		}
		if onProgress != nil {
			onProgress(prog)
		}
		switch info.Status {
		case "completed":
			return nil
		case "failed", "cancelled":
			return &migrationFailure{status: info.Status, desc: strings.TrimSpace(info.ErrorDesc)}
		}
		sleep(ctx, migratePollInterval)
	}
}

func dialMigrateConnWithRetry(ctx context.Context, network, addr string, timeout time.Duration, verify func(net.Conn) error) (*Conn, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		c, err := DialVerified(ctx, network, addr, verify)
		if err == nil {
			return c, nil
		}
		var pv *peerVerifyError
		if errors.As(err, &pv) {
			return nil, err
		}
		lastErr = err
		if ctx.Err() != nil || time.Now().After(deadline) {
			return nil, lastErr
		}
		sleep(ctx, 100*time.Millisecond)
	}
}

func runSuspendMigration(ctx context.Context, c *Conn, args map[string]any, onProgress func(MigrateProgress)) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: start snapshot save: %w", ErrIncompleteSuspend, err)
	}
	if err := c.ExecuteContext(ctx, "migrate", args, migrateCmdTimeout); err != nil {
		var rejected *commandError
		if errors.As(err, &rejected) || isUnsentCommandErr(err) {
			return fmt.Errorf("%w: start snapshot save: %w", ErrIncompleteSuspend, err)
		}
		return &unknownSuspendOutcome{error: fmt.Errorf("start snapshot save: %w", err)}
	}
	if err := waitMigrateDone(ctx, c, onProgress); err != nil {
		var failed *migrationFailure
		if errors.As(err, &failed) {
			return fmt.Errorf("%w: save snapshot: %w", ErrIncompleteSuspend, err)
		}
		return &unknownSuspendOutcome{error: fmt.Errorf("save snapshot: %w", err), migrationStarted: true}
	}
	return nil
}

func isDirectIOErr(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "direct i/o") || strings.Contains(s, "direct-io") || strings.Contains(s, "o_direct")
}

func isConnClosedErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "connection closed") || strings.Contains(s, "eof") || strings.Contains(s, "wsarecv") || strings.Contains(s, "broken pipe")
}
