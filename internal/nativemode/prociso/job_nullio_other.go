//go:build !windows

package prociso

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// RegisterPGID tracks a newly started process group led by the child.
func (j *RuntimeJob) RegisterPGID(pid int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return errors.New("RuntimeJob closed during spawn")
	}
	if pid <= 0 || pid == syscall.Getpgrp() {
		return fmt.Errorf("invalid child process group %d", pid)
	}
	j.pgids = append(j.pgids, pid)
	return nil
}

// SpawnInRuntimeJobNullIO starts a dedicated process group without any pipes.
func SpawnInRuntimeJobNullIO(job *RuntimeJob, exe string, args []string, workDir string) (*NullIOManagedProcess, error) {
	if job == nil {
		return nil, errors.New("RuntimeJob is required")
	}
	job.mu.Lock()
	closed := job.closed
	job.mu.Unlock()
	if closed {
		return nil, errors.New("RuntimeJob is closed")
	}
	// os/exec connects nil Stdin, Stdout and Stderr directly to /dev/null
	// and closes the parent's copies on Start, even if the launch fails.
	cmd := exec.Command(exe, args...)
	cmd.Dir = workDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", exe, err)
	}
	pid := cmd.Process.Pid
	if err := job.RegisterPGID(pid); err != nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		return nil, err
	}
	ct, _ := journal.ProcessCreateTime100ns(uint32(pid))
	return &NullIOManagedProcess{child: StdioManagedProcess{
		stdioCommon: stdioCommon{pid: pid, createTime100ns: ct},
		cmd:         cmd,
	}}, nil
}
