package linuxhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

var ErrNoCompositor = errors.New("external cage or gamescope unavailable; keep the desktop session")

// Compositor describes an externally installed process. No compositor code
// is linked or redistributed. Cage is MIT, Gamescope is BSD-2-Clause.
type Compositor struct {
	Path    string
	License string
}

type KioskCommand struct {
	Path string
	Args []string
	Env  []string
}

// WindowClient capabilities must be probed on the Linux window helper.
// They cannot be inferred from the Windows reims-vmm boot CLI.
type WindowClient struct {
	Path                                        string
	Args                                        []string
	LinuxDMABufV1, NativeFullscreen, ExitHotkey bool
}

// RunKiosk preflights the command before leaving the desktop, checks the
// new seat before launch, then always restores the session. The supervisor
// supplies run to own process lifetimes and call Freeze after all four PIDs
// are isolated. A watchdog uses Session.Restore if the supervisor crashes.
func (s *Session) RunKiosk(ctx context.Context, targetVT int, client WindowClient, hotkey string, run func(context.Context, KioskCommand) error) (err error) {
	if run == nil {
		return errors.New("missing kiosk supervisor")
	}
	c, err := s.ProbeCompositor()
	if err != nil {
		return err
	}
	cmd, err := c.BuildKioskCommand(client, hotkey)
	if err != nil {
		return err
	}
	if err = s.SwitchToTargetVT(ctx, targetVT); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Restore(ctx)) }()
	return run(ctx, cmd)
}

func (s *Session) ProbeCompositor() (Compositor, error) {
	for _, name := range []string{"cage", "gamescope"} {
		path, err := exec.LookPath(name)
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		license := "MIT"
		if name == "gamescope" {
			license = "BSD-2-Clause"
		}
		return Compositor{Path: path, License: license}, nil
	}
	return Compositor{}, ErrNoCompositor
}

// BuildKioskCommand passes flags only to the verified Wayland client after
// "--". linux-dmabuf-v1 is negotiated by that client at Wayland connection.
// The exit chord is reported over input.hotkey by the client.
func (c Compositor) BuildKioskCommand(client WindowClient, hotkey string) (KioskCommand, error) {
	if !filepath.IsAbs(c.Path) {
		return KioskCommand{}, ErrNoCompositor
	}
	if !filepath.IsAbs(client.Path) || !client.LinuxDMABufV1 || !client.NativeFullscreen || !client.ExitHotkey || strings.TrimSpace(hotkey) == "" || strings.ContainsAny(hotkey, "\x00\r\n") {
		return KioskCommand{}, errors.New("Wayland window client lacks verified linux-dmabuf-v1, fullscreen or exit hotkey")
	}
	var args []string
	switch strings.TrimSuffix(filepath.Base(c.Path), ".exe") {
	case "cage":
		args = []string{"-d", "-s"}
	case "gamescope":
		args = []string{"--backend", "drm", "--expose-wayland", "--force-windows-fullscreen"}
	default:
		return KioskCommand{}, ErrNoCompositor
	}
	for _, arg := range client.Args {
		key, _, _ := strings.Cut(arg, "=")
		switch key {
		case "--", "--exit-hotkey", "--native-fullscreen":
			return KioskCommand{}, fmt.Errorf("conflicting window option %q", key)
		}
	}
	args = append(args, "--", client.Path)
	args = append(args, client.Args...)
	args = append(args, "--native-fullscreen", "--exit-hotkey", hotkey)
	// Eliminate inherited display sockets so the compositor cannot silently
	// nest inside the heavy desktop. Preserve logind and runtime directory.
	env := []string{"XDG_SESSION_TYPE=wayland"}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		switch key {
		case "DISPLAY", "WAYLAND_DISPLAY", "WAYLAND_SOCKET", "XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "DESKTOP_SESSION", "WLR_BACKENDS":
			continue
		}
		env = append(env, pair)
	}
	return KioskCommand{Path: c.Path, Args: args, Env: env}, nil
}
