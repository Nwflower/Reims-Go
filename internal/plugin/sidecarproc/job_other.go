//go:build !windows

package sidecarproc

import (
	"os/exec"
	"sync"
	"syscall"
)

func ConfigureSidecarCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func ConfigureDetachedVMProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func ConfigureNestedVMProcess(cmd *exec.Cmd) { ConfigureDetachedVMProcess(cmd) }

func ResumeVMProcess(int) error { return nil }

func IsBreakawayDenied(error) bool { return false }

type SidecarJob struct {
	mu   sync.Mutex
	pgid int
}

func NewSidecarJob(_ uintptr) (*SidecarJob, error) {
	return &SidecarJob{}, nil
}

func (j *SidecarJob) Assign(pid int) error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	j.pgid = pid
	j.mu.Unlock()
	return nil
}

// ContainsPID reports whether pid belongs to this sidecar process group.
func (j *SidecarJob) ContainsPID(pid uint32) bool {
	if j == nil || pid == 0 {
		return false
	}
	j.mu.Lock()
	pg := j.pgid
	j.mu.Unlock()
	if pg <= 0 {
		return false
	}
	pgid, err := syscall.Getpgid(int(pid))
	return err == nil && pgid == pg
}

func (j *SidecarJob) Close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	pg := j.pgid
	j.pgid = 0
	j.mu.Unlock()
	if pg > 0 {
		_ = syscall.Kill(-pg, syscall.SIGKILL)
	}
}
