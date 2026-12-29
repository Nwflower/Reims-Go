//go:build windows

package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL                  = windows.NewLazySystemDLL("kernel32.dll")
	ntdllJournal                 = windows.NewLazySystemDLL("ntdll.dll")
	procGetTickCount64           = kernel32DLL.NewProc("GetTickCount64")
	procProcessIdToSessionId     = kernel32DLL.NewProc("ProcessIdToSessionId")
	procNtQuerySystemInformation = ntdllJournal.NewProc("NtQuerySystemInformation")
)

type systemTimeOfDayInfo struct {
	BootTime      int64
	CurrentTime   int64
	TimeZoneBias  int64
	TimeZoneID    uint32
	Reserved      uint32
	BootTimeBias  uint64
	SleepTimeBias uint64
}

type tokenStatistics struct {
	TokenID            windows.LUID
	AuthenticationID   windows.LUID
	ExpirationTime     int64
	TokenType          uint32
	ImpersonationLevel uint32
	DynamicCharged     uint32
	DynamicAvailable   uint32
	GroupCount         uint32
	PrivilegeCount     uint32
	ModifiedID         windows.LUID
}

// NowFileTime100ns returns the current UTC timestamp in Windows FILETIME
// 100-nanosecond ticks, matching GetProcessTimes creation timestamps.
func NowFileTime100ns() int64 {
	ft := windows.NsecToFiletime(time.Now().UnixNano())
	return int64(uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime))
}

// CurrentTSSessionID returns the caller's Windows Terminal Services Session ID.
func CurrentTSSessionID() uint32 {
	return ProcessTSSessionID(uint32(os.Getpid()))
}

// ProcessTSSessionID queries the Windows Terminal Services Session ID for pid.
func ProcessTSSessionID(pid uint32) uint32 {
	if pid == 0 {
		return 0
	}
	var sid uint32
	r, _, _ := procProcessIdToSessionId.Call(uintptr(pid), uintptr(unsafe.Pointer(&sid)))
	if r == 0 {
		return 0
	}
	return sid
}

// CurrentUserSID returns the current process token user SID string.
func CurrentUserSID() string {
	sid, err := ProcessUserSID(uint32(os.Getpid()))
	if err != nil {
		return ""
	}
	return sid
}

// ProcessUserSID returns the token user SID string for pid.
func ProcessUserSID(pid uint32) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return "", err
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	return tu.User.Sid.String(), nil
}

// CurrentLogonLUID returns the current process token's AuthenticationId LUID
// formatted as 0x%016x.
func CurrentLogonLUID() string {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return ""
	}
	defer tok.Close()
	var stats tokenStatistics
	var retLen uint32
	err := windows.GetTokenInformation(
		tok,
		windows.TokenStatistics,
		(*byte)(unsafe.Pointer(&stats)),
		uint32(unsafe.Sizeof(stats)),
		&retLen,
	)
	if err != nil {
		return ""
	}
	luid := (uint64(uint32(stats.AuthenticationID.HighPart)) << 32) | uint64(stats.AuthenticationID.LowPart)
	return fmt.Sprintf("0x%016x", luid)
}

// BootGeneration returns the approximate Unix boot timestamp in seconds derived
// from GetTickCount64 so cross-reboot stale journals are distinguishable.
func BootGeneration() int64 {
	const (
		systemTimeOfDayInformation = 3
		fileTimeUnixEpochDiff100ns = 116444736000000000
		ticksPerSecond             = 10000000
	)
	var info systemTimeOfDayInfo
	var retLen uint32
	status, _, _ := procNtQuerySystemInformation.Call(
		uintptr(systemTimeOfDayInformation),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if status == 0 && info.BootTime > fileTimeUnixEpochDiff100ns {
		return (info.BootTime - fileTimeUnixEpochDiff100ns) / ticksPerSecond
	}
	r, _, _ := procGetTickCount64.Call()
	return (time.Now().UnixMilli() - int64(uint64(r)) + 500) / 1000
}

// NormalizedImagePath returns a cleaned, lowercase full executable path for pid
// via QueryFullProcessImageNameW.
func NormalizedImagePath(pid uint32) (string, error) {
	if pid == 0 {
		return "", fmt.Errorf("invalid pid 0")
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	return queryHandleImagePath(h)
}

func queryHandleImagePath(h windows.Handle) (string, error) {
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return NormalizePath(windows.UTF16ToString(buf[:size])), nil
}

// NormalizePath canonicalizes an executable path for case-insensitive matching.
func NormalizePath(p string) string {
	cleaned := filepath.Clean(strings.TrimSpace(p))
	return strings.ToLower(cleaned)
}

// ProcessCreateTime100ns returns the Windows FILETIME creation timestamp for pid.
func ProcessCreateTime100ns(pid uint32) (int64, bool) {
	if pid == 0 {
		return 0, false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(h)
	return handleCreateTime100ns(h)
}

func handleCreateTime100ns(h windows.Handle) (int64, bool) {
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0, false
	}
	return int64(uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime)), true
}

// ProcessAliveCheck verifies whether pid is still running with the exact
// expected creation timestamp, distinguishing genuine process exit (false, nil)
// from indeterminate access/query errors (false, err) so recovery fails closed.
func ProcessAliveCheck(pid uint32, expectedCreateTime100ns int64) (bool, error) {
	if pid == 0 || expectedCreateTime100ns <= 0 {
		return false, fmt.Errorf("invalid process identity pid=%d create_time=%d", pid, expectedCreateTime100ns)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND) {
			return false, nil
		}
		return false, fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false, fmt.Errorf("GetExitCodeProcess(%d): %w", pid, err)
	}
	if code != 259 { // STILL_ACTIVE
		return false, nil
	}
	ct, ok := handleCreateTime100ns(h)
	if !ok {
		return false, fmt.Errorf("GetProcessTimes(%d) failed", pid)
	}
	return ct == expectedCreateTime100ns, nil
}

// ProcessAliveWithCreateTime verifies that pid is still running AND has the
// exact expected creation timestamp (defeating PID reuse).
func ProcessAliveWithCreateTime(pid uint32, expectedCreateTime100ns int64) bool {
	alive, err := ProcessAliveCheck(pid, expectedCreateTime100ns)
	return err == nil && alive
}

// FindProcessesSince enumerates running processes matching targetImagePath
// (normalized full path), same Terminal Services session ID, same user SID,
// and GetProcessTimes creation time >= minCreateTime100ns. Used during
// restore_pending recovery to prevent duplicate relaunches across owners.
func FindProcessesSince(targetImagePath string, minCreateTime100ns int64, tsSessionID uint32, userSID string) ([]ProcessIdentity, error) {
	wantPath := NormalizePath(targetImagePath)
	if wantPath == "" || wantPath == "." {
		return nil, fmt.Errorf("empty target image path for deduplication")
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return nil, nil
		}
		return nil, fmt.Errorf("Process32First: %w", err)
	}
	var matches []ProcessIdentity
	for {
		pid := entry.ProcessID
		if pid > 0 && (tsSessionID == 0 || ProcessTSSessionID(pid) == tsSessionID) {
			if id, ok := matchProcessCandidate(pid, wantPath, minCreateTime100ns, userSID); ok {
				matches = append(matches, id)
			}
		}
		if err := windows.Process32Next(snap, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, fmt.Errorf("Process32Next: %w", err)
		}
	}
	return matches, nil
}

func matchProcessCandidate(pid uint32, wantPath string, minCreateTime100ns int64, userSID string) (ProcessIdentity, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ProcessIdentity{}, false
	}
	defer windows.CloseHandle(h)
	ct, ok := handleCreateTime100ns(h)
	if !ok || (minCreateTime100ns > 0 && ct < minCreateTime100ns) {
		return ProcessIdentity{}, false
	}
	imgPath, err := queryHandleImagePath(h)
	if err != nil || imgPath != wantPath {
		return ProcessIdentity{}, false
	}
	if userSID != "" {
		var tok windows.Token
		if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
			return ProcessIdentity{}, false
		}
		tu, err := tok.GetTokenUser()
		_ = tok.Close()
		if err != nil || tu.User.Sid.String() != userSID {
			return ProcessIdentity{}, false
		}
	}
	return ProcessIdentity{PID: pid, CreateTime100ns: ct}, true
}

// SameUserPipeSDDL constructs a Windows SDDL granting access exclusively to
// SYSTEM and userSID (zero Everyone/Users access) for local IPC named pipes,
// parsing and canonicalizing userSID via ConvertStringSidToSidW to defeat
// SDDL injection.
func SameUserPipeSDDL(userSID string) (string, error) {
	sid := strings.TrimSpace(userSID)
	if sid == "" {
		return "", fmt.Errorf("empty Windows user SID")
	}
	parsed, err := windows.StringToSid(sid)
	if err != nil {
		return "", fmt.Errorf("invalid Windows user SID %q: %w", userSID, err)
	}
	canonical := parsed.String()
	if canonical != sid {
		return "", fmt.Errorf("non-canonical Windows user SID %q", userSID)
	}
	return fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;%s)", canonical), nil
}
