//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/atomicfile"
	"github.com/Nwflower/reims-go/internal/executil"
)

// helperDir is the elevated helper's own folder: its recovery journals, the
// status a session reads, its logs. Only SYSTEM and Administrators may write
// there, everyone may read. What the helper reads back from a journal it writes
// to a device's registry entry, so a folder anyone else could have written to is
// not trusted: it is moved aside and made again.
func helperDir() string {
	base := os.Getenv("ProgramData")
	if base == "" {
		base = `C:\ProgramData`
	}
	return filepath.Join(base, "ReimsGo", "usb")
}

// helperKey is the name one device's files carry: its instance ID is not a file
// name (it has backslashes and may carry a serial number).
func helperKey(instanceID string) string {
	sum := sha256.Sum256([]byte(strings.ToUpper(instanceID)))
	return hex.EncodeToString(sum[:8])
}

func journalPath(instanceID string) string {
	return filepath.Join(helperDir(), "session-"+helperKey(instanceID)+".json")
}

func helperStatusPath(instanceID string) string {
	return filepath.Join(helperDir(), "status-"+helperKey(instanceID)+".json")
}

func helperLogPath(instanceID string) string {
	return filepath.Join(helperDir(), "helper-"+helperKey(instanceID)+".log")
}

// helperSocketPath is where a disk helper serves its disk over NBD: a socket
// file in its own folder, which only the person who started the session may
// connect to.
func helperSocketPath(instanceID string) string {
	return filepath.Join(helperDir(), helperKey(instanceID)+".sock")
}

// helperJournal is what one session changed, written before each change so that
// whatever stops the helper can be undone.
type helperJournal struct {
	Device        string   `json:"device"`
	UpperOriginal []string `json:"upper_original"`
	LowerOriginal []string `json:"lower_original"`
	// Children are the device's children this session disabled.
	Children []string `json:"children,omitempty"`
	// FiltersSet says the device's filters were changed and are to be put back.
	FiltersSet bool `json:"filters_set"`
	// DiskInstance is, for a disk session, the disk's device instance.
	DiskInstance string `json:"disk_instance,omitempty"`
	// OfflineDisk is the disk's number while this session has it offline.
	OfflineDisk *int      `json:"offline_disk,omitempty"`
	HelperPID   int       `json:"helper_pid"`
	Started     time.Time `json:"started"`
}

// helperStatus is what a session reads to follow the elevated part.
type helperStatus struct {
	State   string    `json:"state"`
	Message string    `json:"message,omitempty"`
	Updated time.Time `json:"updated"`
}

// The states an elevated helper reports.
const (
	helperPreparing = "preparing"
	helperReady     = "ready"
	helperReplug    = "replug"
	helperRestoring = "restoring"
	helperDone      = "done"
	helperFailed    = "failed"
)

// writeHelperStatus records how the helper is doing; a write that fails leaves
// the last state in place, which the window reads as a session that stopped.
func writeHelperStatus(instanceID, state, message string) {
	status := helperStatus{State: state, Message: message, Updated: time.Now().UTC()}
	if err := atomicfile.WriteJSON(helperStatusPath(instanceID), status, 0o644); err != nil {
		return
	}
}

func readHelperStatus(instanceID string) (helperStatus, bool) {
	raw, err := os.ReadFile(helperStatusPath(instanceID))
	if err != nil {
		return helperStatus{}, false
	}
	var s helperStatus
	if json.Unmarshal(raw, &s) != nil {
		return helperStatus{}, false
	}
	return s, true
}

// ensureHelperDir makes sure both folders exist, are plain folders, and only
// SYSTEM and Administrators can write to them. Needs an administrator.
func ensureHelperDir() error {
	root := filepath.Dir(helperDir())
	for _, dir := range []string{root, helperDir()} {
		info, err := os.Lstat(dir)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				aside := dir + ".untrusted-" + time.Now().Format("20060102150405")
				_ = os.Rename(dir, aside)
			} else if !trustedDir(dir) {
				aside := dir + ".untrusted-" + time.Now().Format("20060102150405")
				_ = os.Rename(dir, aside)
			}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := lockDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// lockDir gives a folder to SYSTEM and Administrators alone. The accounts are
// named by SID, so that a Windows in another language is not a special case.
func lockDir(dir string) error {
	code, out := runTool(filepath.Join(system32(), "icacls.exe"), dir,
		"/inheritance:r",
		"/grant:r", "*S-1-5-18:(OI)(CI)F",
		"/grant:r", "*S-1-5-32-544:(OI)(CI)F",
		"/grant:r", "*S-1-5-32-545:(OI)(CI)RX")
	if code != 0 {
		return fmt.Errorf("usb: locking %s: %s", dir, maskText(out))
	}
	return nil
}

// trustedDir reports whether a folder is not a reparse point.
func trustedDir(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0
}

func system32() string {
	if dir := os.Getenv("SystemRoot"); dir != "" {
		return filepath.Join(dir, "System32")
	}
	return `C:\Windows\System32`
}

func writeJournal(path string, j helperJournal) error {
	return atomicfile.WriteJSON(path, j, 0o644)
}

func readJournal(path string) (helperJournal, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return helperJournal{}, false
	}
	var j helperJournal
	if json.Unmarshal(raw, &j) != nil {
		return helperJournal{}, false
	}
	return j, true
}

// journals lists every session file the helper folder has.
func journals() []string {
	paths, _ := filepath.Glob(filepath.Join(helperDir(), "session-*.json"))
	return paths
}

// runTool runs one of Windows' own tools and returns its exit code and output.
func runTool(name string, args ...string) (int, string) {
	out, err := executil.RunHidden(context.Background(), nil, name, args...)
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else {
			code = -1
		}
	}
	return code, strings.TrimSpace(string(out))
}

// reSerial hides the last part of an instance ID, which is the device's serial
// number or a port's made-up one, from a log line.
var reSerial = regexp.MustCompile(`(?i)(USB(STOR)?\\[^\\\s]+\\)\S+`)

// maskText keeps serial numbers out of logs and out of what the window shows.
func maskText(text string) string { return reSerial.ReplaceAllString(text, "$1…") }
