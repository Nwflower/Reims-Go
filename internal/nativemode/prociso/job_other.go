//go:build !windows

package prociso

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

var (
	// ErrBreakawayDenied is a Windows Job breakaway sentinel.
	ErrBreakawayDenied = errors.New("outer job forbids breakaway")
)

// RuntimeJob tracks a Unix process group reclaimed on Close.
type RuntimeJob struct {
	mu     sync.Mutex
	pgids  []int
	closed bool
}

// NewRuntimeJob creates a process-group lifetime tracker on Unix hosts.
func NewRuntimeJob() (*RuntimeJob, error) {
	return &RuntimeJob{}, nil
}

// Close sends SIGKILL to all managed process groups.
func (j *RuntimeJob) Close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	j.closed = true
	pgids := j.pgids
	j.pgids = nil
	j.mu.Unlock()
	for _, pg := range pgids {
		if pg > 0 {
			_ = syscall.Kill(-pg, syscall.SIGKILL)
		}
	}
}

// ManagedProcess wraps a spawned Unix child process.
type ManagedProcess struct {
	PID  uint32
	cmd  *exec.Cmd
	done chan error
}

// Wait blocks until the child exits or timeout elapses.
func (p *ManagedProcess) Wait(timeout time.Duration) (bool, error) {
	if p == nil || p.done == nil {
		return true, nil
	}
	if timeout < 0 {
		<-p.done
		return true, nil
	}
	select {
	case <-p.done:
		return true, nil
	default:
	}
	if timeout == 0 {
		return false, nil
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-p.done:
		return true, nil
	case <-timer.C:
		return false, nil
	}
}

// TerminateAndWait kills the child process group and waits up to timeout.
func (p *ManagedProcess) TerminateAndWait(timeout time.Duration) error {
	if p == nil || p.PID == 0 {
		return nil
	}
	_ = syscall.Kill(-int(p.PID), syscall.SIGKILL)
	exited, err := p.Wait(timeout)
	if err != nil {
		return err
	}
	if !exited {
		return fmt.Errorf("process pid=%d did not exit within %s", p.PID, timeout)
	}
	return nil
}

// Close is a no-op on Unix (reaped by background Wait goroutine).
func (*ManagedProcess) Close() {}

func spawnUnixWithAttr(exe string, args []string, workDir string, attr *syscall.SysProcAttr) (*ManagedProcess, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(done)
	}()
	return &ManagedProcess{PID: uint32(cmd.Process.Pid), cmd: cmd, done: done}, nil
}

// SpawnInRuntimeJob launches exe in its own process group registered with job.
func SpawnInRuntimeJob(job *RuntimeJob, exe string, args []string, workDir string, _ bool) (*ManagedProcess, error) {
	if job == nil {
		return nil, errors.New("RuntimeJob is required")
	}
	job.mu.Lock()
	if job.closed {
		job.mu.Unlock()
		return nil, errors.New("RuntimeJob is closed")
	}
	job.mu.Unlock()
	proc, err := spawnUnixWithAttr(exe, args, workDir, &syscall.SysProcAttr{Setpgid: true})
	if err != nil {
		return nil, err
	}
	job.mu.Lock()
	if job.closed {
		job.mu.Unlock()
		_ = proc.TerminateAndWait(time.Second)
		return nil, errors.New("RuntimeJob closed during spawn")
	}
	job.pgids = append(job.pgids, int(proc.PID))
	job.mu.Unlock()
	return proc, nil
}

// IsCurrentProcessInJob always reports false on non-Windows hosts.
func IsCurrentProcessInJob() (bool, error) { return false, nil }

// SpawnDetachedIndependent launches Watchdog/Broker in a detached session.
func SpawnDetachedIndependent(exe string, args []string, workDir string) (*ManagedProcess, error) {
	return spawnUnixWithAttr(exe, args, workDir, &syscall.SysProcAttr{Setsid: true})
}

// TerminateProcessByIdentity verifies (pid, expectedCreateTime100ns) before
// sending SIGKILL and polling until exit on Unix hosts.
func TerminateProcessByIdentity(pid uint32, expectedCreateTime100ns int64, timeout time.Duration) error {
	if pid == 0 || expectedCreateTime100ns <= 0 {
		return fmt.Errorf("invalid target process identity pid=%d create_time=%d", pid, expectedCreateTime100ns)
	}
	alive, err := journal.ProcessAliveCheck(pid, expectedCreateTime100ns)
	if err != nil {
		return err
	}
	if !alive {
		return nil
	}
	_ = syscall.Kill(int(pid), syscall.SIGKILL)
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		alive, err := journal.ProcessAliveCheck(pid, expectedCreateTime100ns)
		if err != nil {
			return err
		}
		if !alive {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("process pid=%d did not exit within %s", pid, timeout)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// HasExplorerShell reports false on non-Windows hosts.
func HasExplorerShell() bool { return false }

// EnsureExplorerShellIfExpected is a Windows-only shell recovery hook.
func EnsureExplorerShellIfExpected(bool) error {
	_ = os.Getpid()
	return nil
}
