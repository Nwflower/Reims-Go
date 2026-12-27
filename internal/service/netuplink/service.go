package netuplink

import (
	"context"
	"errors"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/plugin/uplink"
	"github.com/Nwflower/reims-go/internal/qmp"
)

// Guest is the guest-specific side of provider VMs. vmuplink.Guest implements
// it for macOS.
type Guest interface {
	// Recorded is the provider a VM's record names, "" when none.
	Recorded(ctx context.Context, name string) string
	Running(ctx context.Context) ([]string, error)
	// Channel reads a running VM; an empty provider means it left provider mode.
	Channel(ctx context.Context, name string) (provider, socket, mac string, held bool, err error)
	Link(ctx context.Context, name string) (qmp.SocketLocation, string, error)
	Record(ctx context.Context, name, provider string, held bool) error
}

// Prompt is a question the person at the window has to answer.
type Prompt struct {
	PluginID, VM, Title, Message, Confirm, Cancel string
}

// Service applies the controller to the VMs of one host.
type Service struct {
	C     *Controller
	Guest Guest
	// Providers is nil while plugins are not running.
	Providers *uplink.Set
	Locale    func() i18n.Locale
	Log       func(vm, line string)
	// Confirm reports whether the person approved. It must not approve on its
	// own when nobody can be asked.
	Confirm func(ctx context.Context, p Prompt) (bool, error)
}

// ProviderInfo is one plugin uplink a VM can use as its network.
type ProviderInfo struct {
	Ref         string `json:"ref"`
	PluginID    string `json:"plugin_id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// Status is the plugin uplink part of a VM's network settings.
type Status struct {
	// Provider is "" for a VM outside provider mode.
	Provider, Title string
	Providers       []ProviderInfo
	// Problem says why the provider cannot serve the VM; nil when it can or
	// does. NotServing marks a running VM that nothing serves at the moment.
	Problem    error
	NotServing bool
}

func (s Service) lookup(ref string) (uplink.Registered, bool) {
	if s.Providers == nil {
		return uplink.Registered{}, false
	}
	return s.Providers.NetworkProvider(ref)
}

// List returns the active uplinks in the host's language.
func (s Service) List() []ProviderInfo {
	out := []ProviderInfo{}
	if s.Providers == nil {
		return out
	}
	loc := string(s.Locale())
	for _, p := range s.Providers.NetworkProviders() {
		out = append(out, ProviderInfo{Ref: p.Ref, PluginID: p.Contribution.PluginID,
			Title: p.Contribution.Title.Get(loc), Description: p.Contribution.Description.Get(loc)})
	}
	return out
}

// Title is the provider's localized name, or ref when it is not active.
func (s Service) Title(ref string) string {
	if p, ok := s.lookup(ref); ok {
		return p.Contribution.Title.Get(string(s.Locale()))
	}
	return ref
}

// Require resolves an active provider by ref.
func (s Service) Require(ref string) (uplink.Registered, error) {
	if _, _, ok := uplink.ParseRef(ref); !ok {
		return uplink.Registered{}, networkmsg.Error("provider_invalid", nil)
	}
	if p, ok := s.lookup(ref); ok {
		return p, nil
	}
	return uplink.Registered{}, networkmsg.Error("provider_unavailable", nil, "provider", ref)
}

// ConfirmUse asks before a plugin starts to carry a VM's traffic. A VM whose
// record already names the provider was asked before. Refusing, closing or
// timing out the question leaves everything as it was.
func (s Service) ConfirmUse(ctx context.Context, name, ref string) error {
	p, err := s.Require(ref)
	if err != nil {
		return err
	}
	if s.Guest.Recorded(ctx, name) == ref {
		return nil
	}
	loc := s.Locale()
	title := p.Contribution.Title.Get(string(loc))
	ok, err := s.Confirm(ctx, Prompt{
		PluginID: p.Contribution.PluginID, VM: name,
		Title:   networkmsg.Text(loc, "confirm.provider_title", "provider", title),
		Message: networkmsg.Text(loc, "confirm.provider_message", "name", name, "provider", title),
		Confirm: networkmsg.Text(loc, "confirm.provider_allow"),
		Cancel:  networkmsg.Text(loc, "confirm.provider_deny"),
	})
	if err != nil || !ok {
		return networkmsg.Error("provider_declined", err)
	}
	return nil
}

// AttachForStart serves the VM before QEMU connects to the channel. resume
// reuses a sealed channel. Any failure must stop the start.
func (s Service) AttachForStart(ctx context.Context, vm VM, resume bool) error {
	p, err := s.Require(vm.Provider)
	if err != nil {
		return err
	}
	if err := s.C.Attach(ctx, vm, p); err != nil {
		return err
	}
	// A cold start builds a new guest with its link up, so a hold ends here.
	// A resumed guest keeps its link state and stays marked for repair.
	if vm.Held && !resume {
		return s.Guest.Record(ctx, vm.Name, vm.Provider, false)
	}
	return nil
}

func (s Service) vm(ctx context.Context, name string) (VM, error) {
	provider, socket, mac, held, err := s.Guest.Channel(ctx, name)
	return VM{Name: name, Provider: provider, Socket: socket, MAC: mac, Held: held}, err
}

func (s Service) link(ctx context.Context, name string) (Link, error) {
	location, netdev, err := s.Guest.Link(ctx, name)
	return QMPLink{Location: location, NetDev: netdev}, err
}

// SwitchRunning moves a running provider VM to ref, or repairs the same one.
func (s Service) SwitchRunning(ctx context.Context, name, ref string) error {
	next, err := s.Require(ref)
	if err != nil {
		return err
	}
	vm, err := s.vm(ctx, name)
	if err != nil {
		return err
	}
	if vm.Provider == "" {
		return networkmsg.Error("packet_pending", nil)
	}
	link, err := s.link(ctx, name)
	if err != nil {
		return networkmsg.Error("link_refresh", err)
	}
	old, _ := s.lookup(vm.Provider)
	err = s.C.Switch(ctx, Switch{
		VM: vm, Old: old, New: next, Link: link,
		Commit: func() error { return s.Guest.Record(ctx, name, ref, false) },
		Hold: func() error {
			return s.Guest.Record(context.WithoutCancel(ctx), name, vm.Provider, true)
		},
	})
	if err != nil {
		return err
	}
	s.Log(name, networkmsg.Text(s.Locale(), "log.provider_switched"))
	return nil
}

func (s Service) report(name, event string, err error) {
	loc := s.Locale()
	line := networkmsg.Text(loc, "log."+event)
	if err != nil {
		line += " " + networkmsg.Localize(err, loc).Error()
	}
	s.Log(name, line)
}

// Sync restores every running provider VM and reports whether one is worth
// another pass.
func (s Service) Sync(ctx context.Context) (retry bool) {
	if (s.Providers == nil || len(s.Providers.NetworkProviders()) == 0) && !s.C.Any() {
		return false
	}
	names, err := s.Guest.Running(ctx)
	if err != nil {
		return false
	}
	for _, name := range names {
		if ctx.Err() != nil {
			return true
		}
		restore := Restore{
			Name:   name,
			Load:   func() (VM, error) { return s.vm(ctx, name) },
			Lookup: s.lookup,
			Link: func() Link {
				link, err := s.link(ctx, name)
				if err != nil {
					return brokenLink{err}
				}
				return link
			},
			Report: func(event string, err error) { s.report(name, event, err) },
		}
		if !s.C.Restore(ctx, restore) {
			retry = true
		}
	}
	return retry
}

type brokenLink struct{ err error }

func (l brokenLink) SetLink(context.Context, bool) error { return l.err }

// Describe reports the uplink side of a VM's network settings. provider is the
// record's choice ("" outside provider mode), conflict a second network path.
func (s Service) Describe(name, provider string, conflict, held, running bool) Status {
	status := Status{Provider: provider, Title: provider, Providers: s.List()}
	if provider == "" {
		return status
	}
	for _, p := range status.Providers {
		if p.Ref == provider {
			status.Title = p.Title
		}
	}
	_, err := s.Require(provider)
	switch {
	case conflict:
		status.Problem = networkmsg.Error("provider_conflict", nil)
	case err != nil:
		status.Problem = err
	case held || s.C.Held(name):
		status.Problem = networkmsg.Error("provider_held", errors.New("a plugin network switch failed"))
	case running:
		status.NotServing = !s.C.Served(name, provider)
	}
	return status
}
