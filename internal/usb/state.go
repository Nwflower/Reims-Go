// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"github.com/Nwflower/reims-go/internal/atomicfile"

	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Ports is how many USB devices one VM may take at once. It is upstream's
// limit: the VM's xHCI controller has seven ports and the keyboard, the pointer
// and the Guest Tools install disk hold three, so four are left for the person.
const Ports = 4

// How a device is given.
const (
	ModeUSB  = "usb"
	ModeDisk = "disk"
)

// The states a session reports. A session writes its state file before it
// starts a step, so a state that stops changing is the step that stopped.
const (
	StateStarting  = "starting"
	StatePreparing = "preparing"
	StateReplug    = "replug"
	StateReady     = "ready"
	StateConnected = "connected"
	StateEnded     = "ended"
	StateFailed    = "failed"
)

// Why a session ended, or why it could not start: shown beside the device.
const (
	ReasonDetached       = "detached"
	ReasonDeclined       = "declined"
	ReasonRefused        = "refused"
	ReasonForeignDriver  = "foreign_driver"
	ReasonBadDriver      = "bad_driver"
	ReasonDiskInUse      = "disk_in_use"
	ReasonNoMedium       = "no_medium"
	ReasonSeveralDisks   = "several_disks"
	ReasonSystemDisk     = "system_disk"
	ReasonVMFiles        = "vm_files"
	ReasonUnplugged      = "unplugged"
	ReasonNotRestored    = "not_restored"
	ReasonVMEnded        = "vm_ended"
	ReasonNoRedirection  = "no_redirection"
	ReasonNoDiskSupport  = "no_disk_support"
	ReasonHelperEnded    = "helper_ended"
	ReasonAnotherSession = "another_session"
	ReasonError          = "error"
)

// SessionState is what a session writes for the window and the command line.
type SessionState struct {
	Port    int       `json:"port"`
	Device  string    `json:"device"`
	IDs     string    `json:"ids,omitempty"`
	Name    string    `json:"name,omitempty"`
	PID     int       `json:"pid"`
	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Mode    string    `json:"mode,omitempty"`
	Updated time.Time `json:"updated"`
}

// Alive reports whether a session that wrote this state may still be running:
// its heartbeat is two seconds, so a state older than fifteen is a session that
// was ended without writing its end.
func (s SessionState) Alive(now time.Time) bool {
	if s.State == StateEnded || s.State == StateFailed {
		return false
	}
	return now.Sub(s.Updated) < 15*time.Second
}

// Held reports whether the VM has the device now.
func (s SessionState) Held() bool {
	return s.State == StateConnected || s.State == StatePreparing || s.State == StateReplug || s.State == StateReady
}

// StateDir is where a VM's USB sessions keep their state and logs. It is beside
// the VM's configuration, so that it moves with the VM and is cleaned up with it.
func StateDir(vmDir string) string { return filepath.Join(vmDir, "usb") }

func statePath(vmDir string, port int) string {
	return filepath.Join(StateDir(vmDir), "session-"+strconv.Itoa(port)+".json")
}

func stopPath(vmDir string, port int) string {
	return filepath.Join(StateDir(vmDir), "stop-"+strconv.Itoa(port))
}

// LogPath is the log of a port's session.
func LogPath(vmDir string, port int) string {
	return filepath.Join(StateDir(vmDir), "usb-"+strconv.Itoa(port)+".log")
}

// ReadState reads one port's state, or a zero state when there is none.
func ReadState(vmDir string, port int) SessionState {
	raw, err := os.ReadFile(statePath(vmDir, port))
	if err != nil {
		return SessionState{Port: port}
	}
	var s SessionState
	if err := json.Unmarshal(raw, &s); err != nil {
		return SessionState{Port: port}
	}
	s.Port = port
	return s
}

// WriteState writes one port's state whole or not at all.
func WriteState(vmDir string, s SessionState) error {
	if err := os.MkdirAll(StateDir(vmDir), 0o755); err != nil {
		return err
	}
	s.Updated = time.Now().UTC()
	return atomicfile.WriteJSON(statePath(vmDir, s.Port), s, 0o644)
}

// States reads every port's state of one VM, present or not.
func States(vmDir string) []SessionState {
	out := make([]SessionState, 0, Ports)
	for port := 0; port < Ports; port++ {
		out = append(out, ReadState(vmDir, port))
	}
	return out
}

// Active returns the sessions of a VM that may still be running.
func Active(vmDir string, now time.Time) []SessionState {
	var out []SessionState
	for _, s := range States(vmDir) {
		if s.Alive(now) {
			out = append(out, s)
		}
	}
	return out
}

// PortOfDevice returns the live port that has this device, or -1.
func PortOfDevice(vmDir, instanceID string, now time.Time) int {
	for _, s := range Active(vmDir, now) {
		if strings.EqualFold(s.Device, instanceID) {
			return s.Port
		}
	}
	return -1
}

// claimStale is how long a claim may stand with no session behind it. A claim is
// made just before the session starts; the session writes its first state within
// seconds of that, or it never starts and the port is free again.
const claimStale = 30 * time.Second

// claimPath is the file that reserves a port before its session exists.
//
// The window and the command line take ports in different processes, and neither
// sees the other's session until that session writes its first state. Reading
// the state files alone therefore lets both take the same port, and the second
// session to start would unplug the first one's disk. The reservation is the
// file itself: only one process can create it.
func claimPath(vmDir string, port int) string {
	return filepath.Join(StateDir(vmDir), "claim-"+strconv.Itoa(port))
}

// ClaimOfDevice returns the port reserved for a device whose session has not
// written its state yet, or -1. It closes the same window for one device: two
// attaches of it would otherwise both see no live session and take two ports.
func ClaimOfDevice(vmDir, instanceID string) int {
	if instanceID == "" {
		return -1
	}
	for port := 0; port < Ports; port++ {
		raw, err := os.ReadFile(claimPath(vmDir, port))
		if err != nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(string(raw)), instanceID) {
			return port
		}
	}
	return -1
}

// ClaimPort reserves the lowest port that neither a live session nor another
// claim holds, for this device alone. The returned function gives it up: a caller
// that fails after claiming must call it, and so must a session when it ends.
func ClaimPort(vmDir, instanceID string, now time.Time) (int, func(), bool) {
	if err := os.MkdirAll(StateDir(vmDir), 0o755); err != nil {
		return -1, nil, false
	}
	used := make(map[int]bool, Ports)
	for _, s := range Active(vmDir, now) {
		used[s.Port] = true
	}
	for port := 0; port < Ports; port++ {
		if used[port] {
			continue
		}
		if release, ok := takeClaim(vmDir, port, instanceID, now); ok {
			return port, release, true
		}
	}
	return -1, nil, false
}

// takeClaim creates one port's claim file, which only one caller can do. A claim
// whose caller never started a session is taken over once it is old enough.
func takeClaim(vmDir string, port int, instanceID string, now time.Time) (func(), bool) {
	path := claimPath(vmDir, port)
	create := func() error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, werr := f.WriteString(instanceID)
		cerr := f.Close()
		if werr != nil {
			return werr
		}
		return cerr
	}
	err := create()
	if err == nil {
		return func() { _ = os.Remove(path) }, true
	}
	if !errors.Is(err, os.ErrExist) {
		return nil, false
	}
	info, serr := os.Stat(path)
	if serr != nil || now.Sub(info.ModTime()) < claimStale {
		return nil, false
	}
	if rerr := os.Remove(path); rerr != nil {
		return nil, false
	}
	if err := create(); err != nil {
		return nil, false
	}
	return func() { _ = os.Remove(path) }, true
}

// ReleaseClaim gives a port up after its session ended or never started.
func ReleaseClaim(vmDir string, port int) {
	if port < 0 || port >= Ports {
		return
	}
	_ = os.Remove(claimPath(vmDir, port))
}

// ClaimHeld reports whether a port's claim is still there. A session checks it
// at its start: a claim taken over by someone else means this session lost the
// port, and it must not touch the port's device.
func ClaimHeld(vmDir string, port int) bool {
	if port < 0 || port >= Ports {
		return false
	}
	_, err := os.Stat(claimPath(vmDir, port))
	return err == nil
}

// AskStop asks a port's session to give its device back: the session polls the
// file, as a signal would need a handle the window does not have.
func AskStop(vmDir string, port int) error {
	if err := os.MkdirAll(StateDir(vmDir), 0o755); err != nil {
		return err
	}
	return os.WriteFile(stopPath(vmDir, port), []byte("stop\n"), 0o644)
}

// ClearStop removes an earlier stop request before a session starts.
func ClearStop(vmDir string, port int) { _ = os.Remove(stopPath(vmDir, port)) }

func stopAsked(vmDir string, port int) bool {
	_, err := os.Stat(stopPath(vmDir, port))
	return err == nil
}
