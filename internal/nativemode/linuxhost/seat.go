// Package linuxhost orchestrates native-mode seat and resource recovery.
// Linux VT, DRM, input and cgroup behavior on real hardware: 待验证.
package linuxhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

type SeatProbe interface {
	ActiveVT(context.Context) (int, error)
	VerifyDevices(context.Context) error
}

type SeatController interface {
	SwitchVT(context.Context, int) error
}

// SystemSeat uses logind seat0 and the chosen DRM primary and input devices.
// It needs an existing local login session for the target VT.
type SystemSeat struct {
	DRMDevice   string
	InputDevice string
}

// Session is serialized by the journal owner. A watchdog can reconstruct it
// from the same Store and the journal loaded under the recovery lock.
type Session struct {
	Store      *journal.Store
	Journal    *journal.SessionJournal
	Probe      SeatProbe
	Controller SeatController
	CgroupRoot string
	Timeout    time.Duration
	readScope  func(int) (string, error)
	write      func(dir *os.Root, name, value string) error
	scopeID    func(*os.Root) (uint64, uint64, error)
}

func (s *Session) recovery() (*journal.LinuxRecovery, error) {
	if s.Store == nil || s.Journal == nil {
		return nil, errors.New("Linux recovery needs a durable session journal")
	}
	if s.Journal.Linux == nil {
		s.Journal.Linux = &journal.LinuxRecovery{}
	}
	return s.Journal.Linux, nil
}

func (s *Session) seat() (SeatProbe, SeatController) {
	p, c := s.Probe, s.Controller
	if p == nil {
		p = SystemSeat{}
	}
	if c == nil {
		c = SystemSeat{}
	}
	return p, c
}

func validVT(n int) bool { return n >= 1 && n <= 63 }

// SwitchToTargetVT persists the desktop VT before any switch, including a
// switch which times out after logind already accepted it.
func (s *Session) SwitchToTargetVT(ctx context.Context, target int) error {
	rec, err := s.recovery()
	if err != nil {
		return err
	}
	if rec.OriginalVT != 0 || !validVT(target) {
		return errors.New("invalid VT or outstanding VT recovery")
	}
	probe, controller := s.seat()
	original, err := probe.ActiveVT(ctx)
	if err != nil {
		return err
	}
	if !validVT(original) || original == target {
		return fmt.Errorf("invalid original VT %d for target %d", original, target)
	}
	rec.OriginalVT, rec.TargetVT = original, target
	if err = s.Store.Save(s.Journal); err != nil {
		rec.OriginalVT, rec.TargetVT = 0, 0
		return err
	}
	if err = s.activate(ctx, probe, controller, target); err == nil {
		err = probe.VerifyDevices(ctx)
	}
	if err != nil {
		return errors.Join(err, s.RestoreOriginalVT(context.WithoutCancel(ctx)))
	}
	return nil
}

func (s *Session) activate(ctx context.Context, p SeatProbe, c SeatController, vt int) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	if err := c.SwitchVT(ctx, vt); err != nil {
		return fmt.Errorf("switch to VT %d: %w", vt, err)
	}
	for {
		n, err := p.ActiveVT(ctx)
		if err != nil {
			return err
		}
		if n == vt {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for VT %d: %w", vt, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *Session) timeout() time.Duration {
	if s.Timeout > 0 {
		return s.Timeout
	}
	return 3 * time.Second
}

// RestoreOriginalVT is idempotent, including after a crash during rollback.
func (s *Session) RestoreOriginalVT(ctx context.Context) error {
	rec, err := s.recovery()
	if err != nil || rec.OriginalVT == 0 {
		return err
	}
	original, target := rec.OriginalVT, rec.TargetVT
	if !validVT(original) || !validVT(target) || original == target {
		return errors.New("invalid recorded VT pair")
	}
	p, c := s.seat()
	if err = s.activate(ctx, p, c, original); err != nil {
		return err
	}
	rec.OriginalVT, rec.TargetVT = 0, 0
	if err = s.Store.Save(s.Journal); err != nil {
		rec.OriginalVT, rec.TargetVT = original, target
	}
	return err
}

// Restore always attempts the desktop switch even if a thaw needs retrying.
func (s *Session) Restore(ctx context.Context) error {
	// Kernel cgroups and VTs do not survive a reboot. Never replay an
	// old switch or thaw against a new session reusing those names.
	if s.Journal != nil && s.Store != nil && s.Journal.Linux != nil && s.Journal.CrossedBoot() {
		previous := s.Journal.Linux
		s.Journal.Linux = nil
		if err := s.Store.Save(s.Journal); err != nil {
			s.Journal.Linux = previous
			return err
		}
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	return errors.Join(s.Thaw(ctx), s.RestoreOriginalVT(ctx))
}
