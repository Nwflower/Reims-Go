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
	path := NormalizePath(windows.UTF16ToString(buf[:size]))
	if !filepath.IsAbs(path) {
		return "", errors.New("missing full process image path")
	}
	return path, nil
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
	index, faults, err := findBatch([]string{targetImagePath}, minCreateTime100ns, tsSessionID, userSID, open, windows.ProcessIdToSessionId)
	if err == nil {
		err = faults[NormalizePath(targetImagePath)]
	}
	return index[NormalizePath(targetImagePath)], err
}

func FindProcessesSinceBatch(paths []string, since int64, ts uint32, sid string) (map[string][]ProcessIdentity, map[string]error, error) {
	return findBatch(paths, since, ts, sid, windows.OpenProcess, windows.ProcessIdToSessionId)
}

func findBatch(paths []string, since int64, ts uint32, sid string, open openProcessFunc, session func(uint32, *uint32) error) (map[string][]ProcessIdentity, map[string]error, error) {
	matches := make(map[string][]ProcessIdentity, len(paths))
	faults := make(map[string]error)
	var current uint32
	if err := session(uint32(os.Getpid()), &current); err != nil {
		return nil, nil, fmt.Errorf("current session: %w", err)
	}
	names := make(map[string][]string, len(paths))
	for _, path := range paths {
		path = NormalizePath(path)
		if path == "." {
			return nil, nil, errors.New("empty target image path for deduplication")
		}
		if _, ok := matches[path]; ok {
			continue
		}
		matches[path] = nil
		base := filepath.Base(path)
		names[base] = append(names[base], path)
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snap, &entry); err != nil {
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("Process32First: %w", err)
	}

	for {
		pid := entry.ProcessID
		// Avoid querying unrelated protected processes. An unreadable
		// candidate with a matching or unknown name is not a negative match.
		name := windows.UTF16ToString(entry.ExeFile[:])
		targets := names[strings.ToLower(name)]
		if name == "" {
			targets = paths
		}
		if pid > 0 && len(targets) > 0 {
			var candidate uint32
			if err := session(pid, &candidate); err != nil || candidate == current {
				live, err := inspectProcess(pid, open, true)
				if err != nil {
					for _, path := range targets {
						faults[NormalizePath(path)] = fmt.Errorf("inspect dedup candidate %d: %w", pid, err)
					}
				} else if _, wanted := matches[live.ImagePath]; wanted && live.CreateTime100ns >= since && live.TSSessionID == current && (ts == 0 || live.TSSessionID == ts) && (sid == "" || live.UserSID == sid) {
					matches[live.ImagePath] = append(matches[live.ImagePath], ProcessIdentity{PID: pid, CreateTime100ns: live.CreateTime100ns})
				}
			}
		}
		if err := windows.Process32Next(snap, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, nil, fmt.Errorf("Process32Next: %w", err)
		}
	}
	return matches, faults, nil
}

type LiveProcessInfo struct {
	PID             uint32
	CreateTime100ns int64
	ImagePath       string
	TSSessionID     uint32
	UserSID         string
	Elevated        bool
}

func InspectLiveProcess(pid uint32) (LiveProcessInfo, error) {
	return inspectProcess(pid, windows.OpenProcess, false)
}

func inspectProcess(pid uint32, open openProcessFunc, allowExited bool) (LiveProcessInfo, error) {
	var zero LiveProcessInfo
	if pid == 0 {
		return zero, errors.New("invalid pid 0")
	}
	h, err := open(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		if allowExited && (errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND)) {
			return zero, nil
		}
		return zero, err
	}
	defer windows.CloseHandle(h)
	ct, ok := handleCreateTime100ns(h)
	if !ok || ct <= 0 {
		return zero, errors.New("unable to determine process creation time")
	}
	img, err := queryHandleImagePath(h)
	if err != nil {
		return zero, err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(pid, &session); err != nil {
		return zero, err
	}
	if session == 0 {
		return zero, errors.New("non-interactive process session")
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return zero, err
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return zero, err
	}
	sid := tu.User.Sid.String()
	if sid == "" {
		return zero, errors.New("empty process user SID")
	}
	var elev, n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenElevation, (*byte)(unsafe.Pointer(&elev)), uint32(unsafe.Sizeof(elev)), &n); err != nil {
		return zero, err
	}
	return LiveProcessInfo{PID: pid, CreateTime100ns: ct, ImagePath: img, TSSessionID: session, UserSID: sid, Elevated: elev != 0}, nil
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
