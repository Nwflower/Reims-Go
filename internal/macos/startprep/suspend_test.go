package startprep

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/qmp"
)

func TestCleanStaleSuspendBeforeStartWithDeadSocket(t *testing.T) {
	t.Chdir(t.TempDir())
	staged := reims.SuspendStatePath(".") + ".tmp"
	if err := os.WriteFile(staged, []byte("snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	socket := qmp.SocketPath(".")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(socket); err != nil {
		t.Fatalf("dead socket entry: %v", err)
	}
	log := func(line string) { t.Log(line) }
	if err := CleanStaleSuspendBeforeStart(t.Context(), qmp.SocketLocation{Directory: ".", Name: "mac", TempDir: "."}, log, log); err != nil {
		t.Fatalf("cleanup with dead socket: %v", err)
	}
	if _, err := os.Lstat(staged); !os.IsNotExist(err) {
		t.Fatalf("stale state still present or inaccessible: %v", err)
	}
}

func TestCleanStaleSuspendBeforeStartPreservesStateOnProbeError(t *testing.T) {
	for _, tt := range []struct {
		name, op string
		cause    error
	}{
		{"permission denied", "dial", os.ErrPermission},
		{"timeout", "dial", os.ErrDeadlineExceeded},
		{"canceled", "dial", context.Canceled},
		{"error after connection", "read", syscall.ECONNREFUSED},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			staged := reims.SuspendStatePath(dir) + ".tmp"
			socket := qmp.SocketPath(dir)
			for _, path := range []string{staged, socket} {
				if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			probeErr := fmt.Errorf("query QMP: %w", &net.OpError{Op: tt.op, Net: "unix", Err: tt.cause})
			log := func(line string) { t.Log(line) }
			err := cleanStaleSuspendBeforeStart(t.Context(), qmp.SocketLocation{Directory: dir}, log, log, func(_ context.Context, got string) (qmp.VMStatus, error) {
				if got != socket {
					t.Fatalf("socket = %q, want %q", got, socket)
				}
				return qmp.VMStatus{}, probeErr
			})
			if !errors.Is(err, probeErr) {
				t.Fatalf("cleanup = %v, want original probe error %v", err, probeErr)
			}
			if data, err := os.ReadFile(staged); err != nil || string(data) != "data" {
				t.Fatalf("staged state = %q, %v", data, err)
			}
		})
	}
}

func TestCleanStaleSuspendBeforeStartPreservesStateOnUnreadablePID(t *testing.T) {
	dir := t.TempDir()
	staged := reims.SuspendStatePath(dir) + ".tmp"
	if err := os.WriteFile(staged, []byte("snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "qemu.pid"), 0o700); err != nil {
		t.Fatal(err)
	}
	log := func(line string) { t.Log(line) }
	err := CleanStaleSuspendBeforeStart(t.Context(), qmp.SocketLocation{Directory: dir}, log, log)
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || !strings.Contains(err.Error(), "read QEMU PID") {
		t.Fatalf("cleanup = %v, want PID read error", err)
	}
	if data, err := os.ReadFile(staged); err != nil || string(data) != "snapshot" {
		t.Fatalf("staged state = %q, %v", data, err)
	}
}

func TestCleanStaleSuspendBeforeStartFindsNewlyCompletedSnapshot(t *testing.T) {
	dir := t.TempDir()
	staged, meta := reims.SuspendStatePath(dir)+".tmp", reims.SuspendMetaPath(dir)+".tmp"
	for _, path := range []string{staged, qmp.SocketPath(dir)} {
		if err := os.WriteFile(path, []byte("snapshot"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if present, err := reims.InspectSuspendState(dir); present || err != nil {
		t.Fatalf("initial inspection = %t, %v", present, err)
	}
	log := func(line string) { t.Log(line) }
	err := cleanStaleSuspendBeforeStart(t.Context(), qmp.SocketLocation{Directory: dir}, log, log, func(context.Context, string) (qmp.VMStatus, error) {
		if err := os.WriteFile(meta, []byte("metadata"), 0o600); err != nil {
			t.Fatal(err)
		}
		return qmp.VMStatus{}, &net.OpError{Op: "dial", Net: "unix", Err: syscall.ECONNREFUSED}
	})
	if !errors.Is(err, reims.ErrSuspendStatePresent) {
		t.Fatalf("cleanup = %v, want a preserved snapshot error", err)
	}
	for path, want := range map[string]string{staged: "snapshot", meta: "metadata"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
		}
	}
}

func TestCheckSuspendUSBRedir(t *testing.T) {
	probeErr := errors.New("device list unavailable")
	for _, tc := range []struct {
		name     string
		attached bool
		err      error
	}{
		{name: "clear"},
		{name: "attached", attached: true},
		{name: "unknown", err: probeErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := qmp.VMEndpoint{Socket: "vm.sock", Verify: func(net.Conn) error { return nil }}
			calls := 0
			err := checkSuspendUSBRedir(t.Context(), target, func(_ context.Context, ep qmp.VMEndpoint, prefix string) (bool, error) {
				calls++
				if ep.Socket != target.Socket || ep.Verify == nil || prefix != "" {
					t.Fatalf("expected all devices on the verified endpoint, got socket %q, prefix %q", ep.Socket, prefix)
				}
				return tc.attached, tc.err
			})
			if calls != 1 {
				t.Fatalf("device list queried %d times", calls)
			}
			if tc.attached {
				if err == nil || !strings.Contains(err.Error(), "detach") {
					t.Fatalf("expected suspend to require detach, got %v", err)
				}
			} else if !errors.Is(err, tc.err) {
				t.Fatalf("suspend check = %v, want %v", err, tc.err)
			}
		})
	}
}

func TestPrepareSuspendArtifacts(t *testing.T) {
	queryErr := errors.New("QMP unavailable")
	const state, meta = reims.SuspendStateFileName, reims.SuspendMetaFileName
	const stateTmp, metaTmp = state + ".tmp", meta + ".tmp"
	for _, tt := range []struct {
		name       string
		files      []string
		status     qmp.VMStatus
		queryErr   error
		wantQuery  bool
		wantReject bool
	}{
		{name: "no artifacts"},
		{name: "running", files: []string{stateTmp}, status: qmp.VMStatus{Running: true, Status: "running"}, wantQuery: true},
		{name: "postmigrate", files: []string{stateTmp}, status: qmp.VMStatus{Status: "postmigrate"}, wantQuery: true, wantReject: true},
		{name: "finish-migrate", files: []string{stateTmp}, status: qmp.VMStatus{Status: "finish-migrate"}, wantQuery: true, wantReject: true},
		{name: "paused", files: []string{stateTmp}, status: qmp.VMStatus{Status: "paused"}, wantQuery: true, wantReject: true},
		{name: "query failed", files: []string{stateTmp}, queryErr: queryErr, wantQuery: true, wantReject: true},
		{name: "published", files: []string{state, meta}, status: qmp.VMStatus{Running: true}, wantReject: true},
		{name: "recoverable published state", files: []string{state, metaTmp}, status: qmp.VMStatus{Running: true}, wantReject: true},
		{name: "recoverable staged state", files: []string{stateTmp, metaTmp}, status: qmp.VMStatus{Running: true}, wantReject: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range tt.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("snapshot data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var logs []string
			p := &Prep{log: func(msg string) { logs = append(logs, msg) }}
			calls := 0
			socket := qmp.SocketPathForVM(filepath.Join(dir, strings.Repeat("x", 100)), "mac", ".")
			err := p.prepareSuspendArtifacts(context.Background(), dir, socket, func(_ context.Context, got string) (qmp.VMStatus, error) {
				calls++
				if got != socket {
					t.Errorf("query socket = %q, want %q", got, socket)
				}
				return tt.status, tt.queryErr
			})
			if tt.wantQuery && calls != 1 || !tt.wantQuery && calls != 0 {
				t.Fatalf("query calls = %d, want query = %t", calls, tt.wantQuery)
			}
			if tt.wantReject {
				if err == nil || !strings.Contains(err.Error(), "previous suspend data still exists: "+filepath.Join(dir, tt.files[0])) {
					t.Fatalf("prepare = %v, want existing artifact error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tt.queryErr != nil && !errors.Is(err, tt.queryErr) {
				t.Fatalf("prepare error lost QMP error: %v", err)
			}
			for _, name := range tt.files {
				_, err := os.Lstat(filepath.Join(dir, name))
				if tt.wantReject && err != nil || !tt.wantReject && !os.IsNotExist(err) {
					t.Fatalf("stat %s = %v, want preserved = %t", name, err, tt.wantReject)
				}
			}
			if !tt.wantReject && len(tt.files) > 0 {
				if len(logs) != 1 || !strings.Contains(logs[0], "stale suspend") {
					t.Fatalf("cleanup logs = %q", logs)
				}
			} else if len(logs) != 0 {
				t.Fatalf("unexpected cleanup logs = %q", logs)
			}
		})
	}
}

func TestPrepareSuspendArtifactsCleanupError(t *testing.T) {
	dir := t.TempDir()
	path := reims.SuspendStatePath(dir) + ".tmp"
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &Prep{}
	err := p.prepareSuspendArtifacts(context.Background(), dir, qmp.SocketPath(dir), func(context.Context, string) (qmp.VMStatus, error) {
		return qmp.VMStatus{Running: true}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "suspend artifact is a directory: "+path) {
		t.Fatalf("prepare = %v, want directory removal error", err)
	}
}

func TestPrepareSuspendArtifactsRechecksAfterCleanup(t *testing.T) {
	dir := t.TempDir()
	state := reims.SuspendStatePath(dir) + ".tmp"
	meta := reims.SuspendMetaPath(dir) + ".tmp"
	if err := os.WriteFile(state, []byte("snapshot data"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &Prep{}
	err := p.prepareSuspendArtifacts(context.Background(), dir, qmp.SocketPath(dir), func(context.Context, string) (qmp.VMStatus, error) {
		if err := os.WriteFile(meta, []byte("metadata"), 0o600); err != nil {
			t.Fatal(err)
		}
		return qmp.VMStatus{Running: true}, nil
	})
	if err == nil || !strings.Contains(err.Error(), "previous suspend data still exists: "+state) {
		t.Fatalf("prepare = %v, want existing artifact error", err)
	}
	if !reims.HasSuspendState(dir) {
		t.Fatal("snapshot should be recoverable after metadata appears")
	}
}

func TestForceStopDoesNotWaitForVMInspectionOrLock(t *testing.T) {
	// A forced stop must not ask reims-ctl to show the VM before it can
	// invoke stop --force. A stalled owner may also be holding its lock.
	release, err := LockVMForStop(context.Background(), nil, "stalled", true)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestCleanupSuspendAttempt(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		keep bool
	}{
		{"migration failed", fmt.Errorf("%w: disk full", qmp.ErrIncompleteSuspend), false},
		{"seal failed", errors.New("could not publish suspend metadata"), true},
		{"unknown outcome", errors.New("connection closed"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tmp := filepath.Join(t.TempDir(), "suspend.vmstate.tmp")
			if err := os.WriteFile(tmp, []byte("snapshot data"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := cleanupSuspendAttempt(tmp, tt.err); !errors.Is(err, tt.err) {
				t.Fatalf("cleanup lost the save error: %v", err)
			}
			_, err := os.Stat(tmp)
			if tt.keep && err != nil || !tt.keep && !os.IsNotExist(err) {
				t.Fatalf("stat after cleanup = %v, want keep=%t", err, tt.keep)
			}
		})
	}
}

func TestFinishSnapshotResumePreservesSnapshotOnError(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		stop bool
	}{
		{name: "uncertain outcome", err: fmt.Errorf("lost reply: %w", qmp.ErrResumeOutcomeUnknown)},
		{name: "resume failed", err: errors.New("QMP rejected cont"), stop: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := []string{reims.SuspendStatePath(dir), reims.SuspendMetaPath(dir)}
			for _, path := range paths {
				if err := os.WriteFile(path, []byte("saved"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p := &Prep{}
			stops := 0
			if err := p.finishSnapshotResume(dir, tt.err, func() error { stops++; return nil }); !errors.Is(err, tt.err) {
				t.Fatalf("finish resume = %v, want %v", err, tt.err)
			}
			if stops > 1 || (stops == 1) != tt.stop {
				t.Fatalf("stop calls = %d, want stop=%t", stops, tt.stop)
			}
			for _, path := range paths {
				if data, err := os.ReadFile(path); err != nil || string(data) != "saved" {
					t.Fatalf("snapshot artifact %s = %q, %v", path, data, err)
				}
			}
		})
	}
}
