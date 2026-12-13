// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import "strings"

// SessionCommand and HelperCommand are the internal subcommands main.go
// dispatches before the command line: the session that gives one device to one
// VM, and the helper that runs with the administrator's rights.
const (
	SessionCommand = "usb-session"
	HelperCommand  = "usb-helper"
)

// SessionOptions is what one session process is told: which device, which VM,
// and how it is given.
type SessionOptions struct {
	// VMDir is the VM's folder: its state and log live beside it.
	VMDir string
	// Device is the Windows instance ID of the USB device.
	Device string
	// Port is the VM's USB port, 0 to qmp.USBPorts-1.
	Port int
	// QMPPath is the VM's QMP socket.
	QMPPath string
	// Mode is ModeUSB or ModeDisk: how the device is given.
	Mode string
	// ReadOnly serves the disk without writes.
	ReadOnly bool
	// VMPaths are files the VM needs; a disk holding one cannot be given.
	VMPaths []string
}

// SessionArgs is the command line of a session process, for the window and the
// command line to start.
func SessionArgs(kind string, opts SessionOptions) []string {
	args := []string{
		SessionCommand, kind,
		"--vm-dir", opts.VMDir,
		"--device", opts.Device,
		"--port", itoa(opts.Port),
		"--qmp", opts.QMPPath,
	}
	if opts.ReadOnly {
		args = append(args, "--read-only")
	}
	for _, p := range opts.VMPaths {
		if strings.TrimSpace(p) != "" {
			args = append(args, "--vm-path", p)
		}
	}
	return args
}

// vmPathsFrom collects the VM's own files, which a given disk must not hold.
func vmPathsFrom(vmDir string, extra ...string) []string {
	paths := []string{vmDir}
	for _, p := range extra {
		if strings.TrimSpace(p) != "" {
			paths = append(paths, p)
		}
	}
	return paths
}
