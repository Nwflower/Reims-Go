//go:build windows

package reclaim

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"golang.org/x/sys/windows"
)

const (
	cchRMMaxAppName           = 255
	cchRMMaxSvcName           = 63
	cchRMSessionKey           = 32
	rmShutdownOnlyReg         = 0x00000010
	winErrMoreData    uint32  = 234
	wmClose           uintptr = 0x0010
	fileAttrReparse           = 0x00000400
)

var (
	rstrtmgrDLL             = syscall.NewLazyDLL("rstrtmgr.dll")
	procRmStartSession      = rstrtmgrDLL.NewProc("RmStartSession")
	procRmRegisterResources = rstrtmgrDLL.NewProc("RmRegisterResources")
	procRmGetList           = rstrtmgrDLL.NewProc("RmGetList")
	procRmShutdown          = rstrtmgrDLL.NewProc("RmShutdown")
	procRmRestart           = rstrtmgrDLL.NewProc("RmRestart")
	procRmEndSession        = rstrtmgrDLL.NewProc("RmEndSession")

	user32ReclaimDLL          = syscall.NewLazyDLL("user32.dll")
	procEnumWindowsReclaim    = user32ReclaimDLL.NewProc("EnumWindows")
	procGetWindowThreadProcID = user32ReclaimDLL.NewProc("GetWindowThreadProcessId")
	procIsWindowVisibleRec    = user32ReclaimDLL.NewProc("IsWindowVisible")
	procPostMessageWRec       = user32ReclaimDLL.NewProc("PostMessageW")
)

type rmUniqueProcess struct {
	ProcessID        uint32
	ProcessStartTime windows.Filetime
}

type rmProcessInfo struct {
	Process          rmUniqueProcess
	AppName          [cchRMMaxAppName + 1]uint16
	ServiceShortName [cchRMMaxSvcName + 1]uint16
	ApplicationType  uint32
	AppStatus        uint32
	TSSessionID      uint32
	Restartable      int32
}

// RMSession wraps one verified Windows Restart Manager execution session.
// Probe sessions are strictly separated via ProbeRMEligible and immediately
// closed so filtered-out processes can NEVER be shut down by ShutdownRegistered.
type RMSession struct {
	mu           sync.Mutex
	handle       uint32
	open         bool
	verified     bool
	shutdownDone bool
}

func openRawRMSession() (*RMSession, error) {
	if err := procRmStartSession.Find(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRMBlocked, err)
	}
	var handle uint32
	var key [cchRMSessionKey + 1]uint16
	r, _, _ := procRmStartSession.Call(
		uintptr(unsafe.Pointer(&handle)),
		0,
		uintptr(unsafe.Pointer(&key[0])),
	)
	code := uint32(r)
	if code != 0 {
		if IsRMBlockedError(code) {
			return nil, fmt.Errorf("%w (RmStartSession win32=%d)", ErrRMBlocked, code)
		}
		return nil, fmt.Errorf("RmStartSession failed (win32=%d)", code)
	}
	return &RMSession{handle: handle, open: true}, nil
}

func (s *RMSession) registerAndQueryLocked(targets []TargetApp) ([]RMCandidateInfo, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	procs := make([]rmUniqueProcess, 0, len(targets))
	for _, t := range targets {
		if t.PID == 0 || t.CreateTime100ns == 0 {
			continue
		}
		u := uint64(t.CreateTime100ns)
		procs = append(procs, rmUniqueProcess{
			ProcessID: t.PID,
			ProcessStartTime: windows.Filetime{
				LowDateTime:  uint32(u & 0xFFFFFFFF),
				HighDateTime: uint32(u >> 32),
			},
		})
	}
	if len(procs) == 0 {
		return nil, nil
	}
	r, _, _ := procRmRegisterResources.Call(
		uintptr(s.handle),
		0, 0,
		uintptr(len(procs)), uintptr(unsafe.Pointer(&procs[0])),
		0, 0,
	)
	if code := uint32(r); code != 0 {
		return nil, fmt.Errorf("RmRegisterResources failed (win32=%d)", code)
	}

	var needed, count, rebootReasons uint32
	r, _, _ = procRmGetList.Call(
		uintptr(s.handle),
		uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&count)),
		0,
		uintptr(unsafe.Pointer(&rebootReasons)),
	)
	code := uint32(r)
	if code != 0 && code != winErrMoreData {
		return nil, fmt.Errorf("RmGetList size probe failed (win32=%d)", code)
	}
	if needed == 0 {
		return nil, nil
	}
	infos := make([]rmProcessInfo, needed+8)
	count = uint32(len(infos))
	r, _, _ = procRmGetList.Call(
		uintptr(s.handle),
		uintptr(unsafe.Pointer(&needed)),
		uintptr(unsafe.Pointer(&count)),
		uintptr(unsafe.Pointer(&infos[0])),
		uintptr(unsafe.Pointer(&rebootReasons)),
	)
	if code = uint32(r); code != 0 {
		return nil, fmt.Errorf("RmGetList failed (win32=%d)", code)
	}

	candidates := make([]RMCandidateInfo, 0, count)
	for i := uint32(0); i < count; i++ {
		inf := infos[i]
		pid := inf.Process.ProcessID
		ct := int64(uint64(inf.Process.ProcessStartTime.HighDateTime)<<32 | uint64(inf.Process.ProcessStartTime.LowDateTime))
		// Never fall back to caller-supplied image paths when OS query fails;
		// an empty image path fails closed via IsDenylistedImage("").
		img, err := journal.NormalizedImagePath(pid)
		if err != nil {
			img = ""
		}
		elevated := true
		if ev, err := IsProcessElevated(pid); err == nil {
			elevated = ev
		}
		candidates = append(candidates, RMCandidateInfo{
			PID:             pid,
			CreateTime100ns: ct,
			ImagePath:       img,
			TSSessionID:     inf.TSSessionID,
			Restartable:     inf.Restartable != 0,
			RebootReason:    rebootReasons,
			Elevated:        elevated,
		})
	}
	return candidates, nil
}

// ProbeRMEligible opens an isolated temporary RM probe session, evaluates all
// four mandatory safety gates, and immediately closes the probe session without
// ever invoking RmShutdown.
func ProbeRMEligible(targets []TargetApp, currentTSSessionID uint32, protectedPIDs map[uint32]bool) ([]RMCandidateInfo, []SkippedTarget, error) {
	sess, err := openRawRMSession()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = sess.RestoreAndEnd() }()

	sess.mu.Lock()
	defer sess.mu.Unlock()
	candidates, err := sess.registerAndQueryLocked(targets)
	if err != nil {
		return nil, nil, err
	}
	eligible, skipped := FilterRMCandidates(candidates, currentTSSessionID, protectedPIDs)
	return eligible, skipped, nil
}

// PrepareShutdownSession opens a brand-new RM execution session, registers ONLY
// the pre-filtered eligible subset, re-queries RmGetList, and verifies exact
// set equality and all four safety gates before authorizing ShutdownRegistered.
func PrepareShutdownSession(eligible []RMCandidateInfo, currentTSSessionID uint32, protectedPIDs map[uint32]bool) (*RMSession, error) {
	if len(eligible) == 0 {
		return nil, fmt.Errorf("%w: no eligible processes to register", ErrRMUnverified)
	}
	sess, err := openRawRMSession()
	if err != nil {
		return nil, err
	}
	targets := make([]TargetApp, 0, len(eligible))
	for _, e := range eligible {
		targets = append(targets, TargetApp{
			PID:             e.PID,
			CreateTime100ns: e.CreateTime100ns,
			ImagePath:       e.ImagePath,
			TSSessionID:     e.TSSessionID,
			Elevated:        e.Elevated,
		})
	}
	sess.mu.Lock()
	actual, err := sess.registerAndQueryLocked(targets)
	if err != nil {
		sess.mu.Unlock()
		_ = sess.RestoreAndEnd()
		return nil, err
	}
	if err := VerifyRMExactBatch(eligible, actual, currentTSSessionID, protectedPIDs); err != nil {
		sess.mu.Unlock()
		_ = sess.RestoreAndEnd()
		return nil, err
	}
	sess.verified = true
	sess.mu.Unlock()
	return sess, nil
}

// ShutdownRegistered calls RmShutdown with RmShutdownOnlyRegistered (NEVER
// RmForceShutdown) ONLY on a session verified by PrepareShutdownSession.
func (s *RMSession) ShutdownRegistered() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.open {
		return fmt.Errorf("RM session is closed")
	}
	if !s.verified {
		return ErrRMUnverified
	}
	s.shutdownDone = true
	r, _, _ := procRmShutdown.Call(uintptr(s.handle), uintptr(rmShutdownOnlyReg), 0)
	if code := uint32(r); code != 0 {
		return fmt.Errorf("RmShutdown(RmShutdownOnlyRegistered) failed (win32=%d)", code)
	}
	return nil
}

// RestoreAndEnd restarts any shutdown applications via RmRestart (even if
// ShutdownRegistered partially failed) and closes the RM session handle.
func (s *RMSession) RestoreAndEnd() error {
	return s.end(true)
}

// EndSessionOnly releases RM ownership without requesting a restart.
func (s *RMSession) EndSessionOnly() error { return s.end(false) }

func (s *RMSession) end(restart bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.open {
		return nil
	}
	var restartErr error
	if restart && s.shutdownDone {
		r, _, _ := procRmRestart.Call(uintptr(s.handle), 0, 0)
		if code := uint32(r); code != 0 {
			restartErr = fmt.Errorf("RmRestart failed (win32=%d)", code)
		}
		s.shutdownDone = false
	}
	r, _, _ := procRmEndSession.Call(uintptr(s.handle))
	if r != 0 && restartErr == nil {
		restartErr = fmt.Errorf("RmEndSession failed (win32=%d)", r)
	}
	s.open = false
	s.verified = false
	s.handle = 0
	return restartErr
}

// IsProcessElevated reports whether pid runs with an elevated Windows token.
func IsProcessElevated(pid uint32) (bool, error) {
	if pid == 0 {
		return true, fmt.Errorf("invalid pid 0")
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return true, err
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return true, err
	}
	defer tok.Close()
	var elev uint32
	var outLen uint32
	if err := windows.GetTokenInformation(tok, windows.TokenElevation, (*byte)(unsafe.Pointer(&elev)), uint32(unsafe.Sizeof(elev)), &outLen); err != nil {
		return true, err
	}
	return elev != 0, nil
}

// InspectLiveProcess queries OS kernel process metadata directly for pid.
func InspectLiveProcess(pid uint32) (LiveProcessInfo, error) {
	live, err := journal.InspectLiveProcess(pid)
	return LiveProcessInfo(live), err
}

func pinImage(path string) (*os.File, imageKey) {
	f, err := openLockedImage(path)
	if err != nil {
		return nil, imageKey{}
	}
	var i windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &i); err != nil {
		f.Close()
		return nil, imageKey{}
	}
	return f, imageKey{uint64(i.VolumeSerialNumber), uint64(i.FileIndexHigh)<<32 | uint64(i.FileIndexLow)}
}

func checkNoReparsePoint(path string) error {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil {
		return fmt.Errorf("GetFileAttributes(%s): %w", path, err)
	}
	if attrs&fileAttrReparse != 0 {
		return fmt.Errorf("authorized image must not be a reparse point: %s", path)
	}
	return nil
}

var (
	enumCloseMu      sync.Mutex
	enumCloseWindows windowIndex
	enumCloseCB      = sync.OnceValue(func() uintptr {
		return syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
			var pid uint32
			_, _, _ = procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			if _, wanted := enumCloseWindows[pid]; wanted {
				if vis, _, _ := procIsWindowVisibleRec.Call(hwnd); vis != 0 {
					enumCloseWindows[pid] = append(enumCloseWindows[pid], hwnd)
				}
			}
			return 1
		})
	})
)

func collectWindows(index windowIndex) error {
	enumCloseMu.Lock()
	defer enumCloseMu.Unlock()
	enumCloseWindows = index
	defer func() { enumCloseWindows = nil }()
	if ok, _, err := procEnumWindowsReclaim.Call(enumCloseCB(), 0); ok == 0 {
		return fmt.Errorf("EnumWindows: %w", err)
	}
	return nil
}

func postClose(pid uint32, createTime100ns int64, hwnds []uintptr) (bool, error) {
	if len(hwnds) == 0 {
		return false, nil
	}
	for n, hwnd := range hwnds {
		if alive, err := journal.ProcessAliveCheck(pid, createTime100ns); err != nil {
			return n > 0, err
		} else if !alive {
			return true, nil
		}
		var owner uint32
		procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&owner)))
		if owner != pid {
			return n > 0, fmt.Errorf("window owner changed for pid %d", pid)
		}
		if ok, _, err := procPostMessageWRec.Call(hwnd, wmClose, 0, 0); ok == 0 {
			return n > 0, fmt.Errorf("post WM_CLOSE: %w", err)
		}
	}
	return true, nil
}

func launchVerified(cleaned string) (uint32, error) {
	return createImage(cleaned, nil, nil)
}

func lockImage(path string) (func(), error) {
	f, err := openLockedImage(path)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

func openLockedImage(path string) (*os.File, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// Deny substitution or modification of the image across hashing and CreateProcess.
	h, err := windows.CreateFile(ptr, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}
func launchWails(path, digest string, args []string) (uint32, error) {
	unlock, err := lockImage(path)
	if err != nil {
		return 0, err
	}
	defer unlock()
	cleaned, err := validateExecutable(path, digest, true)
	if err != nil {
		return 0, err
	}
	return createImage(cleaned, args, func(pid uint32) error {
		live, err := InspectLiveProcess(pid)
		if err != nil {
			return err
		}
		if live.PID != pid || live.CreateTime100ns <= 0 || live.UserSID == "" || live.UserSID != journal.CurrentUserSID() ||
			live.TSSessionID == 0 || live.TSSessionID != journal.CurrentTSSessionID() || live.ImagePath != journal.NormalizePath(cleaned) {
			return fmt.Errorf("%w: Wails process identity mismatch", ErrUnauthorizedRelaunch)
		}
		alive, err := journal.ProcessAliveCheck(pid, live.CreateTime100ns)
		if err != nil {
			return err
		}
		if !alive {
			return fmt.Errorf("Wails pid %d already exited", pid)
		}
		return nil
	})
}

func createImage(cleaned string, args []string, verify func(uint32) error) (uint32, error) {
	exePtr, err := syscall.UTF16PtrFromString(cleaned)
	if err != nil {
		return 0, err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.NORMAL_PRIORITY_CLASS)
	cmd, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{cleaned}, args...)))
	if err != nil {
		return 0, err
	}
	if verify != nil {
		flags |= windows.CREATE_SUSPENDED
	}
	if err := windows.CreateProcess(exePtr, cmd, nil, nil, false, flags, nil, nil, &si, &pi); err != nil {
		return 0, fmt.Errorf("CreateProcess(%s): %w", cleaned, err)
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	if verify != nil {
		if err := verify(pi.ProcessId); err != nil {
			_ = windows.TerminateProcess(pi.Process, 1)
			return 0, err
		}
		if _, err := windows.ResumeThread(pi.Thread); err != nil {
			_ = windows.TerminateProcess(pi.Process, 1)
			return 0, err
		}
	}
	return pi.ProcessId, nil
}
