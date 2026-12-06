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
	pgid      int
	closeOnce sync.Once
}

func NewSidecarJob(_ uintptr) (*SidecarJob, error) {
	return &SidecarJob{}, nil
}

func (j *SidecarJob) Assign(pid int) error {
	if j != nil {
		j.pgid = pid
	}
	return nil
}

func (j *SidecarJob) Close() {
	if j == nil {
		return
	}
	j.closeOnce.Do(func() {
		if j.pgid > 0 {
			_ = syscall.Kill(-j.pgid, syscall.SIGKILL)
			j.pgid = 0
		}
	})
}
