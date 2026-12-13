//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

// RunDiskSession gives the disk of one host USB device to one running VM: the
// elevated helper makes Windows let go of the disk and serves it over NBD, a
// virtual USB disk reading from that is plugged into the VM, and the session
// watches until the person gives it back, the helper ends (the VM stopped, the
// disk was unplugged) or the device goes. Then the virtual disk is taken out,
// which ends the helper, and Windows has the disk again.
func RunDiskSession(ctx context.Context, opts SessionOptions) int {
	s := newSession(opts, ModeDisk)
	s.logf("giving the disk of " + maskText(opts.Device) + " on port " + itoa(opts.Port))
	listed, ok := findDevice(opts.Device)
	if ok {
		s.state.IDs, s.state.Name = listed.IDs(), listed.Name
	}
	if !ok {
		s.write(StateFailed, ReasonUnplugged, "")
		return 1
	}
	if code := listed.DiskRefusalCode(); code != "" {
		s.write(StateFailed, ReasonRefused, code)
		return 1
	}
	// What can be told without an administrator is told before the prompt: no
	// prompt for a disk that cannot be given.
	choice := chooseDisk(opts.Device, readInventory())
	if !choice.OK() {
		s.write(StateFailed, choice.Reason, choice.Message)
		return 1
	}
	if file := vmFilesOn(choice, opts.VMPaths); file != "" {
		s.write(StateFailed, ReasonVMFiles, "The VM's own files are on this disk: "+file)
		return 1
	}
	disk := *choice.Disk
	s.logf(fmt.Sprintf("disk %d: %s %s, %d MiB, %d-byte sectors, %d volume(s)",
		disk.Number, disk.Vendor, disk.Product, disk.Size>>20, disk.SectorSize, len(choice.Volumes)))
	s.write(StateStarting, "", "")
	ClearStop(opts.VMDir, opts.Port)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.heartbeat(cancel)

	started := time.Now().UTC()
	helper, err := runElevatedHidden(selfExe(), helperArgs("disk-serve", opts.Device, opts.ReadOnly))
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

	// The helper says it is ready once the disk is Windows' no more and the
	// socket listens.
	for {
		if runCtx.Err() != nil {
			return s.finishDisk(runCtx, helper, false, ReasonDetached, "")
		}
		if ended, code := helper.exited(); ended {
			s.write(StateFailed, reasonOfExit(code), helperMessage(opts.Device, code))
			return 1
		}
		if status, ok := readHelperStatus(opts.Device); ok && status.State == helperReady &&
			!status.Updated.Before(started.Add(-time.Second)) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}

	socket := helperSocketPath(opts.Device)
	look := qmp.USBDiskLook{
		SectorSize: disk.SectorSize, ReadOnly: opts.ReadOnly,
		Removable: disk.RemovableMedia, Vendor: disk.Vendor, Product: disk.Product,
	}
	err = s.withQMP(runCtx, func(jobCtx context.Context, conn *qmp.Conn) error {
		// A session process that was ended by force left its virtual disk in the
		// VM; this port is free now, so it goes.
		_ = conn.UnplugUSBDisk(jobCtx, s.opts.Port)
		return conn.PlugUSBDisk(jobCtx, s.opts.Port, socket, look)
	})
	if err != nil {
		reason := ReasonError
		switch {
		case errors.Is(err, qmp.ErrUSBDiskUnsupported):
			reason = ReasonNoDiskSupport
		case runCtx.Err() != nil:
			reason = ReasonDetached
		}
		return s.finishDisk(runCtx, helper, true, reason, err.Error())
	}
	s.write(StateConnected, "", "")
	s.logf(fmt.Sprintf("given to the VM as %s on port %d", qmp.USBDiskKind, opts.Port))

	end := ""
	for {
		if runCtx.Err() != nil {
			end = ReasonDetached
			break
		}
		if ended, code := helper.exited(); ended {
			// The helper ends when QEMU lets go of the disk (the VM stopped) or the
			// disk is gone.
			switch {
			case code == ExitGone:
				end = ReasonUnplugged
			case code == ExitNotRestored:
				end = ReasonNotRestored
			case code == ExitRefused || code == ExitDiskInUse:
				end = reasonOfExit(code)
			case code == ExitOK:
				end = ReasonDetached
			default:
				end = ReasonHelperEnded
			}
			break
		}
		if !devtreePresent(opts.Device) {
			end = ReasonUnplugged
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	return s.finishDisk(runCtx, helper, true, end, "")
}

// finishDisk takes the virtual disk out of the VM (which ends the helper's
// serving), waits for the helper to give the disk back, and writes the end.
func (s *session) finishDisk(ctx context.Context, helper *elevatedProcess, plugged bool, reason, message string) int {
	if plugged {
		closeCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = s.withQMP(closeCtx, func(jobCtx context.Context, conn *qmp.Conn) error {
			return conn.UnplugUSBDisk(jobCtx, s.opts.Port)
		})
		cancel()
	}
	// Without a client the helper also ends when this process does; waiting lets
	// the state say how it ended.
	for i := 0; i < 300; i++ {
		if ended, _ := helper.exited(); ended {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ended, code := helper.exited(); ended && code == ExitNotRestored {
		reason = ReasonNotRestored
	}
	if message == "" && (reason == ReasonHelperEnded || reason == ReasonError) {
		if ended, code := helper.exited(); ended {
			message = "the helper ended with " + itoa(int(code))
		}
	}
	state := StateFailed
	switch reason {
	case ReasonDetached, ReasonVMEnded, ReasonUnplugged:
		state = StateEnded
	}
	s.write(state, reason, message)
	if state == StateEnded {
		return 0
	}
	return 1
}

// HelperMain runs the elevated part: "driver" puts libusb0 under a device,
// "disk-serve" serves a device's disk over NBD.
func HelperMain(args []string) int {
	if len(args) == 0 {
		return ExitUsage
	}
	kind := args[0]
	options := parseOptions(args[1:])
	if kind == "recover" {
		return Repair(helperLogger("recover"))
	}
	device := firstOption(options, "--device")
	parent := atoi(firstOption(options, "--parent"))
	if device == "" || parent <= 0 {
		return ExitUsage
	}
	log := helperLogger(device)
	switch kind {
	case "driver":
		return RunDriverHelper(device, parent, log)
	case "disk-serve":
		return RunDiskHelper(device, parent, firstOption(options, "--read-only") == "true", log)
	}
	return ExitUsage
}

// helperLogger appends to the helper's log for one device.
func helperLogger(device string) func(string) {
	if err := ensureHelperDir(); err != nil {
		return func(string) {}
	}
	path := helperLogPath(device)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return func(string) {}
	}
	return func(message string) {
		_, _ = f.WriteString(time.Now().Format("2006-01-02 15:04:05.000") + " " + maskText(message) + "\n")
	}
}

// SessionMain runs a session: "forward" gives a device to a VM, "disk" its disk.
func SessionMain(args []string) int {
	if len(args) == 0 {
		return 1
	}
	kind := args[0]
	options := parseOptions(args[1:])
	opts := SessionOptions{
		VMDir:    firstOption(options, "--vm-dir"),
		Device:   firstOption(options, "--device"),
		Port:     atoi(firstOption(options, "--port")),
		QMPPath:  firstOption(options, "--qmp"),
		ReadOnly: firstOption(options, "--read-only") == "true",
		VMPaths:  options["--vm-path"],
	}
	if opts.VMDir == "" || opts.Device == "" || opts.QMPPath == "" ||
		opts.Port < 0 || opts.Port >= qmp.USBPorts {
		return 1
	}
	// The port was reserved by whoever asked for this session. A claim that is
	// gone means the port is no longer this session's: someone took it over, and
	// touching its device would unplug that session's disk.
	if !ClaimHeld(opts.VMDir, opts.Port) {
		return 1
	}
	defer ReleaseClaim(opts.VMDir, opts.Port)
	truncateLog(opts.VMDir, opts.Port)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A session ends when the window or the command line that started it asks it
	// to, through its stop file, or when the console is closed.
	go func() {
		for {
			time.Sleep(time.Second)
			if stopAsked(opts.VMDir, opts.Port) {
				cancel()
				return
			}
		}
	}()
	switch kind {
	case "forward":
		return RunForwardSession(ctx, opts)
	case "disk":
		return RunDiskSession(ctx, opts)
	}
	return 1
}

// parseOptions reads "--name value" pairs; a name given twice collects its
// values in order.
func parseOptions(args []string) map[string][]string {
	out := map[string][]string{}
	for i := 0; i < len(args); i++ {
		name := args[i]
		if len(name) < 3 || name[0] != '-' || name[1] != '-' {
			continue
		}
		if i+1 < len(args) && (len(args[i+1]) < 2 || args[i+1][0] != '-') {
			out[name] = append(out[name], args[i+1])
			i++
			continue
		}
		out[name] = append(out[name], "true")
	}
	return out
}

// firstOption is the first value given for a name, or "".
func firstOption(options map[string][]string, name string) string {
	if values := options[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// atoi reads a number, 0 where it is not one.
func atoi(text string) int {
	value := 0
	negative := false
	for i, r := range text {
		if i == 0 && r == '-' {
			negative = true
			continue
		}
		if r < '0' || r > '9' {
			return 0
		}
		value = value*10 + int(r-'0')
	}
	if negative {
		return -value
	}
	return value
}
