package lifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/Nwflower/reims-go/internal/driver"
)

// WithSidecarCall binds the caller from the same plugin generation as the router.
func (s *Service) WithSidecarCall(call func(context.Context, string, string, any, any) error) *Service {
	s.sidecarCall = call
	return s
}

// HasActiveSessions checks live sessions independently of disk inventory, which
// can silently omit a running VM whose configuration has become unreadable.
func (s *Service) HasActiveSessions(ctx context.Context) (bool, error) {
	if s == nil || s.router == nil || s.reg == nil {
		return false, errors.New("driver registry unavailable")
	}
	var active bool
	var errs []error
	for _, d := range s.router.Drivers() {
		if err := ctx.Err(); err != nil {
			return active, err
		}
		running, err := s.driverActive(ctx, d)
		active = active || running
		if err != nil {
			errs = append(errs, fmt.Errorf("active sessions for driver %q: %w", d.ID(), err))
		}
	}
	return active, errors.Join(errs...)
}

func (s *Service) driverActive(ctx context.Context, d driver.Driver) (bool, error) {
	switch rep := d.(type) {
	case interface {
		HasActiveSessions(context.Context) (bool, error)
	}:
		return rep.HasActiveSessions(ctx)
	case interface{ HasActiveSessions() bool }:
		return rep.HasActiveSessions(), nil
	case *driver.SidecarDriver:
		owner, ok := s.reg.GuestDriverOwner(d.ID())
		if !ok || owner == "" || s.sidecarCall == nil {
			return false, errors.New("sidecar session probe unavailable")
		}
		var result struct {
			Active *bool `json:"active"`
		}
		if err := s.sidecarCall(ctx, owner, "driver/hasActiveSessions", nil, &result); err != nil {
			return false, err
		}
		if result.Active == nil {
			return false, errors.New("missing sidecar active session status")
		}
		return *result.Active, nil
	default:
		// The built-in reims-ctl and Stambha drivers query process state via List.
		if d.ID() != driver.BuiltinReimsMacOSDriverID && d.ID() != driver.BuiltinStambhaDriverID {
			return false, errors.New("driver has no active session probe")
		}
		active, _, err := s.router.CheckDriverRunning(ctx, d.ID())
		return active, err
	}
}
