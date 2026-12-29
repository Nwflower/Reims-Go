//go:build !windows

package prociso

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
)

// StdioManagedProcess wraps a RuntimeJob-owned Unix child process started in
// its own dedicated process group (Setpgid: true, NEVER sharing the Agent PGID)
// with stdio pipes and single-waiter semantics.
type StdioManagedProcess struct {
	stdioCommon
	cmd *exec.Cmd

	waitOnce sync.Once
	exitCode int
	waitErr  error
}

// SpawnInRuntimeJobWithStdio launches exe in a dedicated process group
// registered with job and exposes its stdio pipes.
func SpawnInRuntimeJobWithStdio(job *RuntimeJob, exe string, args []string, workDir string, onSpawned func(uint32, int64) error) (*StdioManagedProcess, error) {
	if job == nil {
		return nil, errors.New("RuntimeJob is required")
	}
	job.mu.Lock()
	if job.closed {
		job.mu.Unlock()
		return nil, errors.New("RuntimeJob is closed")
	}
	job.mu.Unlock()

	cmd := exec.Command(exe, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	ct, err := job.startChild(cmd, onSpawned)
	if err != nil {
		return nil, err
	}

	return &StdioManagedProcess{
		stdioCommon: stdioCommon{
			pid:             cmd.Process.Pid,
			createTime100ns: ct,
			stdin:           stdin,
			stdout:          stdout,
			stderr:          stderr,
		},
		cmd: cmd,
	}, nil
}

// Wait reaps the child at most once and caches its exit code.
func (p *StdioManagedProcess) Wait() (int, error) {
	p.waitOnce.Do(func() {
		err := p.cmd.Wait()
		if err == nil {
			p.exitCode = 0
			return
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			p.exitCode = exitErr.ExitCode()
			p.waitErr = err
			return
		}
		p.exitCode = -1
		p.waitErr = err
	})
	return p.exitCode, p.waitErr
}

// Kill forcibly terminates ONLY the child's own dedicated process group.
func (p *StdioManagedProcess) Kill() error {
	if p.pid <= 0 {
		return nil
	}
	return syscall.Kill(-p.pid, syscall.SIGKILL)
}
