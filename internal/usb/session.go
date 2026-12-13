//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

// session is one device given to one running VM.
type session struct {
	opts SessionOptions
	mode string
	logf func(string)

	mu    sync.Mutex
	state SessionState
}

func newSession(opts SessionOptions, mode string) *session {
	s := &session{opts: opts, mode: mode}
	s.logf = s.fileLog()
	s.state = SessionState{
		Port: opts.Port, Device: opts.Device, PID: os.Getpid(), Mode: mode,
		State: StateStarting, Updated: time.Now().UTC(),
	}
	return s
}

// fileLog appends to the port's log, with serial numbers left out.
func (s *session) fileLog() func(string) {
	path := LogPath(s.opts.VMDir, s.opts.Port)
	_ = os.WriteFile(path, nil, 0o644)
	var mu sync.Mutex
	return func(message string) {
		line := fmt.Sprintf("%s %s\n", time.Now().Format("2006-01-02 15:04:05.000"), maskText(message))
		mu.Lock()
		defer mu.Unlock()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err != nil {
			return
		}
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}

// write records the state, and logs it when it changed.
func (s *session) write(state, reason, message string) {
	s.mu.Lock()
	changed := s.state.State != state || s.state.Reason != reason
	s.state.State = state
	s.state.Reason = reason
	s.state.Message = message
	s.mu.Unlock()
	if err := WriteState(s.opts.VMDir, s.state); err != nil {
		s.logf("state not written: " + err.Error())
	}
	if changed {
		line := "state " + state
		if reason != "" {
			line += " (" + reason + ")"
		}
		if message != "" {
			line += ": " + message
		}
		s.logf(line)
	}
}

// heartbeat writes the state again every two seconds while the session lives, so
// that a state that stopped changing is a session that stopped, and stops when
// the person asks for the device back.
func (s *session) heartbeat(stop context.CancelFunc) {
	go func() {
		for {
			time.Sleep(2 * time.Second)
			if stopAsked(s.opts.VMDir, s.opts.Port) {
				stop()
				return
			}
			s.mu.Lock()
			state := s.state
			s.mu.Unlock()
			if state.State == StateEnded || state.State == StateFailed {
				return
			}
			_ = WriteState(s.opts.VMDir, state)
		}
	}()
}

// withQMP opens the VM's QMP connection for one job.
func (s *session) withQMP(ctx context.Context, job func(context.Context, *qmp.Conn) error) error {
	jobCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := qmp.Dial(jobCtx, "unix", s.opts.QMPPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	return job(jobCtx, conn)
}

// RunForwardSession gives one device to the running VM as itself: the elevated
// helper puts libusb0 under it, a usb-redir port is made in the VM, and the
// guest's requests are carried to the device until the person detaches it, the VM
// ends or the device is gone. A device that leaves and comes back within a while
// (an iPhone switching its mode, a replug) is given to the guest again on the
// same port.
func RunForwardSession(ctx context.Context, opts SessionOptions) int {
	s := newSession(opts, ModeUSB)
	s.logf("forwarding " + maskText(opts.Device) + " on port " + itoa(opts.Port))
	listed, ok := findDevice(opts.Device)
	if ok {
		s.state.IDs, s.state.Name = listed.IDs(), listed.Name
	}
	if !ok {
		s.write(StateFailed, ReasonUnplugged, "")
		return 1
	}
	if code := listed.RefusalCode(); code != "" {
		s.write(StateFailed, ReasonRefused, code)
		return 1
	}
	s.write(StateStarting, "", "")
	ClearStop(opts.VMDir, opts.Port)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.heartbeat(cancel)

	helper, err := runElevatedHidden(selfExe(), []string{
		"usb-helper", "driver", "--device", opts.Device, "--parent", itoa(os.Getpid()),
	})
	if errors.Is(err, ErrElevationDeclined) {
		s.write(StateFailed, ReasonDeclined, "")
		return 1
	}
	if err != nil {
		s.write(StateFailed, ReasonError, err.Error())
		return 1
	}
	defer helper.close()
	s.write(StatePreparing, "", "")

	path, ok := s.waitDriverReady(runCtx, helper)
	if !ok {
		return 1
	}
	return s.forward(runCtx, helper, path)
}

// waitDriverReady waits until the elevated helper has put libusb0 under the
// device and the device is there through it.
func (s *session) waitDriverReady(ctx context.Context, helper *elevatedProcess) (string, bool) {
	for {
		select {
		case <-ctx.Done():
			s.write(StateEnded, ReasonDetached, "")
			return "", false
		case <-time.After(300 * time.Millisecond):
		}
		if ended, code := helper.exited(); ended {
			s.write(StateFailed, reasonOfExit(code), helperMessage(s.opts.Device, code))
			return "", false
		}
		status, has := readHelperStatus(s.opts.Device)
		if has && status.State == helperReplug && s.state.State != StateReplug {
			s.write(StateReplug, "", status.Message)
		}
		if has && (status.State == helperReady || status.State == helperReplug) &&
			devtreePresent(s.opts.Device) {
			if path := libusb0PathOf(s.opts.Device); path != "" {
				return path, true
			}
		}
	}
}

// forward carries the guest's requests to the device until the session ends.
func (s *session) forward(ctx context.Context, helper *elevatedProcess, first string) int {
	socket := qmp.USBRedirSocketPath(s.opts.VMDir, s.opts.Port)
	err := s.withQMP(ctx, func(jobCtx context.Context, conn *qmp.Conn) error {
		if !conn.USBRedirSupported(jobCtx) {
			return errors.New("the runtime has no usb-redir device")
		}
		return conn.OpenUSBRedirPort(jobCtx, s.opts.Port, socket)
	})
	if err != nil {
		reason := ReasonVMEnded
		if strings.Contains(strings.ToLower(err.Error()), "usb-redir") {
			reason = ReasonNoRedirection
		}
		if ctx.Err() != nil {
			reason = ReasonDetached
		}
		s.write(StateFailed, reason, err.Error())
		return 1
	}

	reason := ReasonDetached
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.withQMP(closeCtx, func(jobCtx context.Context, conn *qmp.Conn) error {
			return conn.CloseUSBRedirPort(jobCtx, s.opts.Port)
		})
		s.write(StateEnded, reason, "")
	}()

	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		reason = ReasonVMEnded
		s.logf("the guest port could not be reached: " + err.Error())
		return 1
	}
	link, err := openRedirLink(conn, "Reims-Go USB")
	if err != nil {
		s.logf("usbredir: " + err.Error())
		reason = ReasonVMEnded
		return 1
	}
	defer link.close()
	host := newRedirHost(link, s.logf)
	host.OnRejected(func() { s.logf("QEMU refused the device") })
	hostDone := make(chan struct{})
	go func() {
		host.Run()
		close(hostDone)
	}()

	path := first
	for round := 1; ; round++ {
		if ctx.Err() != nil || hostDoneClosed(hostDone) {
			break
		}
		if path == "" {
			// Gone: back within a while (a mode switch, a replug), or the session ends.
			since := time.Now()
			for path == "" && time.Since(since) < 20*time.Second && ctx.Err() == nil &&
				!hostDoneClosed(hostDone) {
				if ended, _ := helper.exited(); ended {
					break
				}
				time.Sleep(100 * time.Millisecond)
				if devtreePresent(s.opts.Device) {
					path = libusb0PathOf(s.opts.Device)
				}
			}
			if path == "" {
				if ctx.Err() == nil && !hostDoneClosed(hostDone) {
					if ended, code := helper.exited(); ended {
						reason = reasonOfExit(code)
					} else {
						reason = ReasonUnplugged
					}
				}
				break
			}
			s.logf(fmt.Sprintf("round %d: back after %d ms", round, time.Since(since).Milliseconds()))
		}
		dev, err := openForwardedDevice(path, s.opts.Device, s.logf)
		if err != nil {
			s.logf(fmt.Sprintf("round %d: not open yet: %v", round, err))
			path = ""
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if err := host.Attach(dev); err != nil {
			s.logf(fmt.Sprintf("round %d: %v", round, err))
			_ = dev.Close()
			path = ""
			continue
		}
		s.write(StateConnected, "", "")
		select {
		case <-dev.Gone():
		case <-hostDone:
		case <-ctx.Done():
		}
		host.Detach(dev)
		_ = dev.Close()
		path = ""
		if ctx.Err() == nil && !hostDoneClosed(hostDone) {
			s.write(StatePreparing, "", "")
			s.logf(fmt.Sprintf("round %d: the device has gone", round))
		}
	}
	if ctx.Err() != nil {
		reason = ReasonDetached
	} else if hostDoneClosed(hostDone) {
		reason = ReasonVMEnded
	}
	host.Close()
	return 0
}

// openForwardedDevice opens the device behind libusb0, in the configuration
// Windows put it in.
func openForwardedDevice(path, instanceID string, log func(string)) (*libusb0Device, error) {
	probe, err := openLibusb0(path, false)
	if err != nil {
		return nil, err
	}
	configuration, err := probe.getConfiguration()
	probe.close()
	if err != nil {
		return nil, err
	}
	return openLibusb0Device(path, configuration, instanceID, log)
}

func hostDoneClosed(done chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// helperMessage is what the window says when an elevated helper ended with a code
// of its own.
func helperMessage(instanceID string, code uint32) string {
	if status, ok := readHelperStatus(instanceID); ok && status.Message != "" {
		return status.Message
	}
	return "helper exit " + itoa(int(code))
}

// reasonOfExit maps an elevated helper's exit code to a session reason.
func reasonOfExit(code uint32) string {
	switch code {
	case ExitRefused:
		return ReasonRefused
	case ExitForeignDriver:
		return ReasonForeignDriver
	case ExitBadDriver:
		return ReasonBadDriver
	case ExitDiskInUse:
		return ReasonDiskInUse
	case ExitNoMedium:
		return ReasonNoMedium
	case ExitSeveralDisks:
		return ReasonSeveralDisks
	case ExitSystemDisk:
		return ReasonSystemDisk
	case ExitNotRestored:
		return ReasonNotRestored
	}
	return ReasonError
}

// truncateLog empties a port's log before a session starts.
func truncateLog(vmDir string, port int) {
	if err := os.MkdirAll(StateDir(vmDir), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(LogPath(vmDir, port), nil, 0o644)
}

// helperArgs is the command line of an elevated helper.
func helperArgs(kind, device string, readOnly bool) []string {
	args := []string{HelperCommand, kind, "--device", device, "--parent", itoa(os.Getpid())}
	if readOnly {
		args = append(args, "--read-only")
	}
	return args
}
