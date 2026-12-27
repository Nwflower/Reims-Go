package netuplink

import (
	"context"
	"errors"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/plugin/uplink"
	"github.com/Nwflower/reims-go/internal/qmp"
)

// Link drives the guest's network card link.
type Link interface {
	SetLink(ctx context.Context, up bool) error
}

// QMPLink sets the link over a new QMP session per command, so a timed out
// reply can never be read as the answer to the next one.
type QMPLink struct {
	Location qmp.SocketLocation
	NetDev   string
}

// SetLink implements Link.
func (l QMPLink) SetLink(ctx context.Context, up bool) error {
	q, err := qmp.Dial(ctx, "unix", l.Location.Resolve())
	if err != nil {
		return err
	}
	defer q.Close()
	return q.Execute("set_link", map[string]any{"name": l.NetDev, "up": up})
}

// Switch moves a running VM to another uplink, or attaches its own again.
type Switch struct {
	// VM carries the channel and the provider recorded before the switch.
	VM VM
	// Old is that provider when it is active; the zero value when it is not.
	Old, New uplink.Registered
	Link     Link
	// Commit records New. Hold records the previous provider as held.
	Commit, Hold func() error
}

// Switch runs: link down, release the old uplink and prove the channel silent,
// attach the new one and prove it owns the listener, record it, link up.
//
// A failure at any step ends in one state: nothing listens, the link is down,
// the record names the previous provider and marks it held. The user repairs it
// by applying a plugin network again, which runs the same steps.
func (c *Controller) Switch(ctx context.Context, s Switch) error {
	defer c.vms.Lock(s.VM.Name)()
	key := keyOf(s.VM.Name)
	// A record without a link (the manager restarted) still means the old
	// provider may hold the channel.
	if _, ok := c.get(key); !ok && s.Old.Provider != nil {
		c.put(key, link{provider: s.Old, name: s.VM.Name, socket: s.VM.Socket})
	}
	started := time.Now()
	if err := s.Link.SetLink(ctx, false); err != nil {
		return c.holdOffline(ctx, s, networkmsg.Error("link_refresh", err))
	}
	if err := c.release(ctx, key); err != nil {
		return c.holdOffline(ctx, s, err)
	}
	if err := c.attach(ctx, s.VM, s.New); err != nil {
		return c.holdOffline(ctx, s, err)
	}
	if err := s.Commit(); err != nil {
		return c.holdOffline(ctx, s, networkmsg.Error("config_save", err))
	}
	if err := c.waitLinkDown(ctx, started); err != nil {
		return c.holdOffline(ctx, s, err)
	}
	if err := s.Link.SetLink(ctx, true); err != nil {
		return c.holdOffline(ctx, s, networkmsg.Error("link_refresh", err))
	}
	c.setHeld(key, false)
	return nil
}

func (c *Controller) waitLinkDown(ctx context.Context, since time.Time) error {
	hold := c.LinkDown
	if hold == 0 {
		hold = linkDownTime
	}
	timer := time.NewTimer(hold - time.Since(since))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// holdOffline runs even when ctx was cancelled. It reports whether the guest is
// proven offline: either nothing listens on the channel or the link is down.
func (c *Controller) holdOffline(ctx context.Context, s Switch, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	key := keyOf(s.VM.Name)
	c.setHeld(key, true)
	errs := []error{cause, c.release(ctx, key)}
	offline := silent(s.VM.Socket) == nil
	if err := s.Link.SetLink(ctx, false); err != nil {
		errs = append(errs, err)
	} else {
		offline = true
	}
	if s.Hold != nil {
		errs = append(errs, s.Hold())
	}
	code := "provider_held"
	if !offline {
		code = "provider_unconfirmed"
	}
	return networkmsg.Error(code, errors.Join(errs...), "provider", s.New.Ref)
}
