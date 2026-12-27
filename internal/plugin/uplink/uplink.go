// Package uplink is the networkProviders extension point: the contribution a
// plugin declares, the registry of active providers and the Sidecar adapter.
package uplink

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// Permission is what a plugin must request to carry VM traffic.
const Permission = "vm:network"

// maxPerPlugin bounds how many uplinks one plugin lists in the host's network
// settings.
const maxPerPlugin = 4

var (
	rePluginID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)+$`)
	reID       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// Contribution declares one uplink a VM can use as its only network. The host
// lists it next to its own network modes.
type Contribution struct {
	ID          string             `json:"id"`
	Title       i18n.LocalizedText `json:"title"`
	Description i18n.LocalizedText `json:"description,omitempty"`
	PluginID    string             `json:"pluginId,omitempty"`
}

// Provider serves VM uplinks for one contribution. The host calls Attach
// before the guest needs the network and Detach when it no longer does.
// OwnerPID is the process that must own the listener; the host checks it.
type Provider interface {
	Attach(ctx context.Context, req pluginproto.NetworkAttachParams) error
	Detach(ctx context.Context, req pluginproto.NetworkDetachParams) error
	OwnerPID() int
}

// Registered binds a contribution to the provider that serves it. Ref is the
// stable "<plugin id>/<provider id>" name a VM's network record stores.
type Registered struct {
	Ref          string
	Contribution Contribution
	Provider     Provider
}

// ParseRef splits a ref and rejects anything that could not have come from a
// valid manifest.
func ParseRef(ref string) (pluginID, providerID string, ok bool) {
	pluginID, providerID, ok = strings.Cut(ref, "/")
	if !ok || !rePluginID.MatchString(pluginID) || !reID.MatchString(providerID) {
		return "", "", false
	}
	return pluginID, providerID, true
}

// Validate checks the contributions of one manifest. External plugins must
// serve them from a Sidecar and request Permission.
func Validate(list []Contribution, external bool, sidecar string, permissions []string) error {
	if len(list) == 0 {
		return nil
	}
	if len(list) > maxPerPlugin {
		return fmt.Errorf("too many network providers (at most %d per plugin)", maxPerPlugin)
	}
	if external && strings.TrimSpace(sidecar) == "" {
		return errors.New("plugin declaring networkProviders requires entry.sidecar")
	}
	if external && !slices.Contains(permissions, Permission) {
		return fmt.Errorf("plugin declaring networkProviders must request permission %q", Permission)
	}
	seen := map[string]bool{}
	for _, c := range list {
		if !reID.MatchString(c.ID) {
			return fmt.Errorf("invalid network provider id %q", c.ID)
		}
		if seen[c.ID] {
			return fmt.Errorf("duplicate network provider id %q", c.ID)
		}
		seen[c.ID] = true
		if !c.Title.HasAny() {
			return fmt.Errorf("network provider %q is missing a localized title", c.ID)
		}
	}
	return nil
}

// Set holds the active providers. The zero value is ready to use.
type Set struct {
	mu   sync.RWMutex
	refs map[string]Registered
}

// AddNetworkProvider registers one uplink of pluginID and returns the function
// that removes it.
func (s *Set) AddNetworkProvider(pluginID string, c Contribution, p Provider) (remove func()) {
	if c.ID == "" || p == nil {
		return func() {}
	}
	c.PluginID = pluginID
	ref := pluginID + "/" + c.ID
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refs == nil {
		s.refs = map[string]Registered{}
	}
	s.refs[ref] = Registered{Ref: ref, Contribution: c, Provider: p}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.refs, ref)
	}
}

// NetworkProviders lists the active uplinks ordered by ref.
func (s *Set) NetworkProviders() []Registered {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Registered, 0, len(s.refs))
	for _, r := range s.refs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// NetworkProvider returns an active uplink by ref.
func (s *Set) NetworkProvider(ref string) (Registered, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.refs[ref]
	return r, ok
}

// Supervisor is the part of a Sidecar supervisor the adapter needs.
type Supervisor interface {
	Call(ctx context.Context, method string, params, result any) error
	IsRunning() bool
	Hold() (release func())
	PID() int
}

// sidecar forwards attach and detach to a Sidecar and keeps it from being
// reclaimed as idle while any VM is attached: the uplink lives in that
// process, not in a call.
type sidecar struct {
	sup   Supervisor
	mu    sync.Mutex
	holds map[string]func()
}

// Scope ties a registration to one plugin activation.
type Scope interface {
	PluginID() string
	OnDispose(func())
}

// Wire serves every contribution of a plugin from its Sidecar until sc is disposed.
func Wire(set *Set, sc Scope, list []Contribution, sup Supervisor) {
	for _, c := range list {
		sc.OnDispose(set.AddNetworkProvider(sc.PluginID(), c, NewSidecar(sup)))
	}
}

// NewSidecar serves a contribution from the plugin's Sidecar.
func NewSidecar(sup Supervisor) Provider {
	return &sidecar{sup: sup, holds: map[string]func(){}}
}

func holdKey(ref pluginproto.VMRef) string {
	return strings.ToLower(ref.DriverID) + ":" + strings.ToLower(ref.Name)
}

func (p *sidecar) OwnerPID() int { return p.sup.PID() }

func (p *sidecar) Attach(ctx context.Context, req pluginproto.NetworkAttachParams) error {
	var res pluginproto.NetworkAttachResult
	if err := p.sup.Call(ctx, pluginproto.NetworkAttachMethod, req, &res); err != nil {
		return err
	}
	if !res.Listening {
		return errors.New("network provider did not report a listening socket")
	}
	key := holdKey(req.Ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	// A restarted Sidecar is a new instance; hold the one that listens now.
	if release := p.holds[key]; release != nil {
		release()
	}
	p.holds[key] = p.sup.Hold()
	return nil
}

func (p *sidecar) Detach(ctx context.Context, req pluginproto.NetworkDetachParams) error {
	key := holdKey(req.Ref)
	p.mu.Lock()
	release := p.holds[key]
	delete(p.holds, key)
	p.mu.Unlock()
	if release != nil {
		defer release()
	}
	// A Sidecar that is not running holds no socket. Starting one only to
	// detach would also restart a provider the user just disabled.
	if !p.sup.IsRunning() {
		return nil
	}
	return p.sup.Call(ctx, pluginproto.NetworkDetachMethod, req, nil)
}
