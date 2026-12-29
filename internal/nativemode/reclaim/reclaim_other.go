//go:build !windows

package reclaim

import (
	"fmt"
	"os"
	"syscall"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// RMSession is a Windows-only Restart Manager handle; stubbed cleanly off Windows.
type RMSession struct{}

// ProbeRMEligible returns ErrRMBlocked on non-Windows hosts.
func ProbeRMEligible([]TargetApp, uint32, map[uint32]bool) ([]RMCandidateInfo, []SkippedTarget, error) {
	return nil, nil, ErrRMBlocked
}

func launchWails(string, string, []string) (uint32, error) {
	return 0, fmt.Errorf("verified Wails .exe launch requires Windows")
}

// PrepareShutdownSession returns ErrRMBlocked on non-Windows hosts.
func PrepareShutdownSession([]RMCandidateInfo, uint32, map[uint32]bool) (*RMSession, error) {
	return nil, ErrRMBlocked
}

// ShutdownRegistered is a no-op off Windows.
func (*RMSession) ShutdownRegistered() error { return ErrRMBlocked }

// RestoreAndEnd is a no-op off Windows.
func (*RMSession) RestoreAndEnd() error  { return nil }
func (*RMSession) EndSessionOnly() error { return nil }

// IsProcessElevated reports whether pid runs as UID 0 on Unix hosts, failing
// closed when /proc/<pid>/status cannot be read.
func IsProcessElevated(pid uint32) (bool, error) {
	uid, err := journal.ProcessUID(pid)
	if err != nil {
		return true, err
	}
	return uid == 0, nil
}

// InspectLiveProcess reads live process metadata from /proc on Unix hosts.
func InspectLiveProcess(pid uint32) (LiveProcessInfo, error) {
	if pid == 0 {
		return LiveProcessInfo{}, fmt.Errorf("invalid pid 0")
	}
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok || ct == 0 {
		return LiveProcessInfo{}, fmt.Errorf("cannot read process start time for pid %d", pid)
	}
	img, err := journal.NormalizedImagePath(pid)
	if err != nil {
		return LiveProcessInfo{}, err
	}
	sid, err := journal.ProcessUserSID(pid)
	if err != nil {
		return LiveProcessInfo{}, err
	}
	elev, err := IsProcessElevated(pid)
	if err != nil {
		return LiveProcessInfo{}, err
	}
	return LiveProcessInfo{
		PID:             pid,
		CreateTime100ns: ct,
		ImagePath:       img,
		TSSessionID:     0,
		UserSID:         sid,
		Elevated:        elev,
	}, nil
}

func checkNoReparsePoint(string) error { return nil }

func collectWindows(windowIndex) error { return nil }

func postClose(pid uint32, _ int64, _ []uintptr) (bool, error) {
	if err := syscall.Kill(int(pid), syscall.SIGTERM); err != nil {
		return false, err
	}
	return true, nil
}

func lockImage(string) (func(), error) { return func() {}, nil }

func launchVerified(cleaned string) (uint32, error) {
	proc, err := os.StartProcess(cleaned, []string{cleaned}, &os.ProcAttr{
		Sys: &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return 0, err
	}
	pid := uint32(proc.Pid)
	_ = proc.Release()
	return pid, nil
}

// Advisory locks cannot prevent in-place writes. Always read the whole image.
func pinImage(string) (*os.File, imageKey) { return nil, imageKey{} }
