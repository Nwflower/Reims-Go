package linuxhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

const (
	loginService = "org.freedesktop.login1"
	seatPath     = "/org/freedesktop/login1/seat/seat0"
)

// ActiveVT checks logind's active session on the physical seat. Reject remote,
// inactive, foreign-user and non-VT sessions even when device files are readable.
func (SystemSeat) ActiveVT(ctx context.Context) (int, error) {
	bus, err := dbus.SystemBus()
	if err != nil {
		return 0, err
	}
	var active dbus.Variant
	if err = bus.Object(loginService, seatPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, loginService+".Seat", "ActiveSession").Store(&active); err != nil {
		return 0, err
	}
	var session struct {
		ID   string
		Path dbus.ObjectPath
	}
	if err = active.Store(&session); err != nil || session.ID == "" || !session.Path.IsValid() {
		return 0, errors.New("no active logind session on seat0")
	}
	var props map[string]dbus.Variant
	if err = bus.Object(loginService, session.Path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, loginService+".Session").Store(&props); err != nil {
		return 0, err
	}
	var user struct {
		UID  uint32
		Path dbus.ObjectPath
	}
	var vt uint32
	if props["User"].Store(&user) != nil || int(user.UID) != os.Getuid() || props["Remote"].Value() != false || props["Active"].Value() != true ||
		props["VTNr"].Store(&vt) != nil || !validVT(int(vt)) {
		return 0, errors.New("no authorized local logind VT session")
	}
	return int(vt), nil
}

func (SystemSeat) SwitchVT(ctx context.Context, vt int) error {
	if !validVT(vt) {
		return fmt.Errorf("invalid VT %d", vt)
	}
	bus, err := dbus.SystemBus()
	if err != nil {
		return err
	}
	return bus.Object(loginService, seatPath).CallWithContext(ctx, loginService+".Seat.SwitchTo", 0, uint32(vt)).Err
}

func openDevice(device, prefix string, mode int) (int, error) {
	if device == "" {
		devices, err := filepath.Glob(prefix + "[0-9]*")
		if err != nil || len(devices) == 0 {
			return -1, fmt.Errorf("no devices matching %s", prefix)
		}
		device = devices[0]
	}
	if _, err := strconv.ParseUint(strings.TrimPrefix(device, prefix), 10, 32); !strings.HasPrefix(device, prefix) || err != nil {
		return -1, fmt.Errorf("invalid device %q", device)
	}
	fd, err := unix.Open(device, mode|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return -1, err
	}
	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFCHR {
		unix.Close(fd)
		return -1, fmt.Errorf("not a character device: %s", device)
	}
	return fd, nil
}

func (s SystemSeat) VerifyDevices(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	input, err := openDevice(s.InputDevice, "/dev/input/event", unix.O_RDONLY)
	if err != nil {
		return fmt.Errorf("input device: %w", err)
	}
	defer unix.Close(input)
	drm, err := openDevice(s.DRMDevice, "/dev/dri/card", unix.O_RDWR)
	if err != nil {
		return fmt.Errorf("DRM device: %w", err)
	}
	defer unix.Close(drm)       // release master before handing off to the compositor
	const drmSetMaster = 0x641e // DRM_IO(0x1e), Linux x86-64
	if err = unix.IoctlSetInt(drm, drmSetMaster, 0); err != nil {
		return fmt.Errorf("acquire DRM master: %w", err)
	}
	return ctx.Err()
}
