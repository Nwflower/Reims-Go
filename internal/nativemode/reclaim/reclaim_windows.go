//go:build windows

package reclaim

import (
	"fmt"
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.open {
		return nil
	}
	var restartErr error
	if s.shutdownDone {
		r, _, _ := procRmRestart.Call(uintptr(s.handle), 0, 0)
		if code := uint32(r); code != 0 {
			restartErr = fmt.Errorf("RmRestart failed (win32=%d)", code)
		}
		s.shutdownDone = false
	}
	_, _, _ = procRmEndSession.Call(uintptr(s.handle))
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
	if pid == 0 {
		return LiveProcessInfo{}, fmt.Errorf("invalid pid 0")
	}
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok || ct == 0 {
		return LiveProcessInfo{}, fmt.Errorf("cannot read process creation time for pid %d", pid)
	}
	img, err := journal.NormalizedImagePath(pid)
	if err != nil || img == "" {
		return LiveProcessInfo{}, fmt.Errorf("cannot read process image path for pid %d: %w", pid, err)
	}
	sid, err := journal.ProcessUserSID(pid)
	if err != nil || sid == "" {
		return LiveProcessInfo{}, fmt.Errorf("cannot read process user SID for pid %d: %w", pid, err)
	}
	elev, err := IsProcessElevated(pid)
	if err != nil {
		return LiveProcessInfo{}, fmt.Errorf("cannot read elevation for pid %d: %w", pid, err)
	}
	return LiveProcessInfo{
		PID:             pid,
		CreateTime100ns: ct,
		ImagePath:       img,
		TSSessionID:     journal.ProcessTSSessionID(pid),
		UserSID:         sid,
		Elevated:        elev,
	}, nil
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
	enumClosePID     uint32
	enumCloseWindows []uintptr
	enumCloseCB      = sync.OnceValue(func() uintptr {
		return syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
			var pid uint32
			_, _, _ = procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
			if pid == enumClosePID {
				if vis, _, _ := procIsWindowVisibleRec.Call(hwnd); vis != 0 {
					enumCloseWindows = append(enumCloseWindows, hwnd)
				}
			}
			return 1
		})
	})
)

// Send WM_CLOSE to all visible windows, rechecking process identity before
// each dispatch. A partial dispatch error leaves the WAL delivery unknown.
func sendGracefulClose(pid uint32, createTime100ns int64) (bool, error) {
	enumCloseMu.Lock()
	enumClosePID = pid
	enumCloseWindows = nil
	_, _, _ = procEnumWindowsReclaim.Call(enumCloseCB(), 0)
	hwnds := append([]uintptr(nil), enumCloseWindows...)
	enumCloseWindows = nil
	enumCloseMu.Unlock()

	if len(hwnds) == 0 {
		return false, nil
	}
	for _, hwnd := range hwnds {
		if alive, err := journal.ProcessAliveCheck(pid, createTime100ns); err != nil {
			return false, err
		} else if !alive {
			return true, nil
		}
		if ok, _, err := procPostMessageWRec.Call(hwnd, wmClose, 0, 0); ok == 0 {
			return false, fmt.Errorf("post WM_CLOSE: %w", err)
		}
	}
	return true, nil
}

// LaunchAuthorizedImage starts a user-authorized, digest-verified executable
// path with zero untrusted command-line arguments and zero inherited handles.
func LaunchAuthorizedImage(imagePath, expectedSHA256 string) (uint32, error) {
	cleaned, err := validateAuthorizedImagePath(imagePath, expectedSHA256)
	if err != nil {
		return 0, err
	}
	return createImage(cleaned, nil)
}

func launchWails(path, digest string) (uint32, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	// Deny substitution or modification of the image across hashing and CreateProcess.
	h, err := windows.CreateFile(ptr, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	cleaned, err := validateExecutable(path, digest, true)
	if err != nil {
		return 0, err
	}
	return createImage(cleaned, func(pid uint32) error {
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

func createImage(cleaned string, verify func(uint32) error) (uint32, error) {
	exePtr, err := syscall.UTF16PtrFromString(cleaned)
	if err != nil {
		return 0, err
	}
	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.NORMAL_PRIORITY_CLASS)
	if err := windows.CreateProcess(exePtr, nil, nil, nil, false, flags, nil, nil, &si, &pi); err != nil {
		return 0, fmt.Errorf("CreateProcess(%s): %w", cleaned, err)
	}
	_ = windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	if verify != nil {
		if err := verify(pi.ProcessId); err != nil {
			return 0, err
		}
	}
	return pi.ProcessId, nil
}
