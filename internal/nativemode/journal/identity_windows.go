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
	ntdllJournal                 = windows.NewLazySystemDLL("ntdll.dll")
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
	if windows.ProcessIdToSessionId(pid, &sid) != nil {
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

// BootGeneration uses only the kernel boot timestamp. A wall-clock estimate
// could incorrectly relax the TS session check during the same boot.
func BootGeneration() int64 {
	const systemTimeOfDayInformation = 3
	if procNtQuerySystemInformation.Find() != nil {
		return 0
	}
	var info systemTimeOfDayInfo
	var retLen uint32
	status, _, _ := procNtQuerySystemInformation.Call(
		uintptr(systemTimeOfDayInformation),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
		uintptr(unsafe.Pointer(&retLen)),
	)
	return kernelBootGeneration(status, info.BootTime)
}

func kernelBootGeneration(status uintptr, bootTime int64) int64 {
	const fileTimeUnixEpochDiff100ns = 116444736000000000
	if status != 0 || bootTime <= fileTimeUnixEpochDiff100ns {
		return 0
	}
	return (bootTime - fileTimeUnixEpochDiff100ns) / 10000000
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

// FindProcessesSince enumerates running processes matching targetImagePath
// (normalized full path), same Terminal Services session ID, same user SID,
// and GetProcessTimes creation time >= minCreateTime100ns. Used during
// restore_pending recovery to prevent duplicate relaunches across owners.
func FindProcessesSince(targetImagePath string, minCreateTime100ns int64, tsSessionID uint32, userSID string) ([]ProcessIdentity, error) {
	return findProcessesSince(targetImagePath, minCreateTime100ns, tsSessionID, userSID, windows.OpenProcess)
}

type openProcessFunc func(uint32, bool, uint32) (windows.Handle, error)

func findProcessesSince(targetImagePath string, minCreateTime100ns int64, tsSessionID uint32, userSID string, open openProcessFunc) ([]ProcessIdentity, error) {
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
	wantName := filepath.Base(wantPath)
	for {
		pid := entry.ProcessID
		// Avoid querying unrelated protected processes. An unreadable
		// candidate with a matching or unknown name is not a negative match.
		name := windows.UTF16ToString(entry.ExeFile[:])
		if pid > 0 && (name == "" || strings.EqualFold(name, wantName)) {
			id, err := matchProcessCandidate(pid, wantPath, minCreateTime100ns, tsSessionID, userSID, open)
			if err != nil {
				return nil, fmt.Errorf("inspect dedup candidate %d: %w", pid, err)
			}
			if id.PID != 0 {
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

func matchProcessCandidate(pid uint32, wantPath string, minCreateTime100ns int64, tsSessionID uint32, userSID string, open openProcessFunc) (ProcessIdentity, error) {
	h, err := open(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND) {
			return ProcessIdentity{}, nil // exited since the snapshot
		}
		return ProcessIdentity{}, err
	}
	defer windows.CloseHandle(h)
	if tsSessionID != 0 {
		var session uint32
		if err := windows.ProcessIdToSessionId(pid, &session); err != nil {
			return ProcessIdentity{}, err
		}
		if session != tsSessionID {
			return ProcessIdentity{}, nil
		}
	}
	ct, ok := handleCreateTime100ns(h)
	if !ok || ct <= 0 {
		return ProcessIdentity{}, errors.New("unable to determine process creation time")
	}
	if ct < minCreateTime100ns {
		return ProcessIdentity{}, nil
	}
	imgPath, err := queryHandleImagePath(h)
	if err != nil {
		return ProcessIdentity{}, err
	}
	if imgPath != wantPath {
		return ProcessIdentity{}, nil
	}
	if userSID != "" {
		var tok windows.Token
		if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
			return ProcessIdentity{}, err
		}
		tu, err := tok.GetTokenUser()
		_ = tok.Close()
		if err != nil {
			return ProcessIdentity{}, err
		}
		if tu.User.Sid.String() != userSID {
			return ProcessIdentity{}, nil
		}
	}
	return ProcessIdentity{PID: pid, CreateTime100ns: ct}, nil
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
