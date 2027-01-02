package fyrun

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

func parseDisplayMode(resolution string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(resolution))
	if s == "" {
		return "1280x720", nil
	}
	if idx := strings.IndexAny(s, " @"); idx > 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, "x")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid display resolution %q (expected WIDTHxHEIGHT)", resolution)
	}
	w, err1 := strconv.Atoi(parts[0])
	h, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || w < 640 || h < 480 || w > 65535 || h > 65535 {
		return "", fmt.Errorf("display resolution %q out of supported range 640x480..65535x65535", resolution)
	}
	return fmt.Sprintf("%dx%d", w, h), nil
}

func audioEnabled(opts LaunchOptions) bool {
	if !opts.Audio {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(opts.AudioBackend), "none")
}

// VirtioFSExport describes a single host directory exported over --virtio-fs.
type VirtioFSExport struct {
	Tag      string
	HostDir  string
	ReadOnly bool
}

func (e VirtioFSExport) validate() error {
	tag := strings.TrimSpace(e.Tag)
	dir := strings.TrimSpace(e.HostDir)
	if tag == "" || len(tag) > 36 || strings.ContainsAny(tag, "=\x00\r\n") {
		return fmt.Errorf("invalid virtio-fs tag %q", e.Tag)
	}
	if dir == "" || !filepath.IsAbs(dir) || strings.ContainsAny(dir, "\x00\r\n") {
		return fmt.Errorf("invalid virtio-fs directory %q", e.HostDir)
	}
	return nil
}

func (e VirtioFSExport) flagValue() string {
	val := strings.TrimSpace(e.Tag) + "=" + filepath.Clean(strings.TrimSpace(e.HostDir))
	if e.ReadOnly {
		val += ":ro"
	}
	return val
}

func (opts LaunchOptions) validatePeripherals() error {
	if p := opts.USBHostPath; p != "" && (strings.TrimSpace(p) == "" || strings.ContainsAny(p, "\x00\r\n")) {
		return errors.New("invalid FyRun USB host device path")
	}
	if ep := opts.WirelessBusEndpoint; ep != "" && (strings.TrimSpace(ep) == "" || strings.ContainsAny(ep, "\x00\r\n")) {
		return errors.New("invalid FyRun wireless bus endpoint")
	}
	if opts.VirtioFS != nil {
		if err := opts.VirtioFS.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (opts LaunchOptions) peripheralHelpFlags() []string {
	var flags []string
	if opts.Trackpad {
		flags = append(flags, "--usb-trackpad")
	}
	if strings.TrimSpace(opts.USBHostPath) != "" {
		flags = append(flags, "--usb-host")
	}
	if strings.TrimSpace(opts.WirelessBusEndpoint) != "" {
		flags = append(flags, "--wireless-bus")
	}
	if opts.VirtioFS != nil {
		flags = append(flags, "--virtio-fs")
	}
	return flags
}

func (opts LaunchOptions) appendPeripheralArgs(args []string) []string {
	if opts.Trackpad {
		args = append(args, "--usb-trackpad")
	}
	if p := strings.TrimSpace(opts.USBHostPath); p != "" {
		args = append(args, "--usb-host", p)
	}
	if ep := strings.TrimSpace(opts.WirelessBusEndpoint); ep != "" {
		args = append(args, "--wireless-bus", ep)
	}
	if opts.VirtioFS != nil {
		args = append(args, "--virtio-fs", opts.VirtioFS.flagValue())
	}
	return args
}
