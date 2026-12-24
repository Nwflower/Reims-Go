package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// maxNetworkProvidersPerPlugin bounds how many uplinks one plugin lists in the
// host's network settings.
const maxNetworkProvidersPerPlugin = 4

// NetworkProvider serves VM uplinks for one networkProviders contribution.
// The host calls Attach before the guest needs the network and Detach when it
// no longer does.
type NetworkProvider interface {
	Attach(ctx context.Context, req pluginproto.NetworkAttachParams) error
	Detach(ctx context.Context, req pluginproto.NetworkDetachParams) error
}

// RegisteredNetworkProvider binds a networkProviders contribution to the
// provider that serves it. Ref is the stable "<plugin id>/<provider id>" name
// a VM's network record stores.
type RegisteredNetworkProvider struct {
	Ref          string
	Contribution NetworkProviderContribution
	Provider     NetworkProvider
}

// NetworkProviderRef names a provider across plugins.
func NetworkProviderRef(pluginID, providerID string) string {
	return pluginID + "/" + providerID
}

// ParseNetworkProviderRef splits a ref made by NetworkProviderRef and rejects
// anything that could not have come from a valid manifest.
func ParseNetworkProviderRef(ref string) (pluginID, providerID string, ok bool) {
	pluginID, providerID, ok = strings.Cut(ref, "/")
	if !ok || !reReverseDomainID.MatchString(pluginID) || !reContributionID.MatchString(providerID) {
		return "", "", false
	}
	return pluginID, providerID, true
}

func validateNetworkProviders(m Manifest, builtin bool) error {
	providers := m.Contributes.NetworkProviders
	if len(providers) == 0 {
		return nil
	}
	if len(providers) > maxNetworkProvidersPerPlugin {
		return fmt.Errorf("too many network providers (at most %d per plugin)", maxNetworkProvidersPerPlugin)
	}
	if !builtin {
		if strings.TrimSpace(m.Entry.Sidecar) == "" {
			return errors.New("plugin declaring networkProviders requires entry.sidecar")
		}
		if !slices.Contains(m.Permissions, "vm:network") {
			return errors.New("plugin declaring networkProviders must request permission \"vm:network\"")
		}
	}
	seen := map[string]bool{}
	for _, p := range providers {
		if !reContributionID.MatchString(p.ID) {
			return fmt.Errorf("invalid network provider id %q", p.ID)
		}
		if seen[p.ID] {
			return fmt.Errorf("duplicate network provider id %q", p.ID)
		}
		seen[p.ID] = true
		if !p.Title.HasAny() {
			return fmt.Errorf("network provider %q is missing a localized title", p.ID)
		}
	}
	return nil
}

// RegisterNetworkProvider registers one uplink scoped to sc.
func (r *Registry) RegisterNetworkProvider(sc *Scope, contrib NetworkProviderContribution, provider NetworkProvider) {
	if contrib.ID == "" || provider == nil {
		return
	}
	contrib.PluginID = sc.PluginID()
	ref := NetworkProviderRef(sc.PluginID(), contrib.ID)
	entry := RegisteredNetworkProvider{Ref: ref, Contribution: contrib, Provider: provider}
	r.mu.Lock()
	r.networkProviders[ref] = entry
	r.mu.Unlock()
	sc.OnDispose(func() {
		r.mu.Lock()
		delete(r.networkProviders, ref)
		r.mu.Unlock()
	})
}

// NetworkProviders lists the active uplinks ordered by ref.
func (r *Registry) NetworkProviders() []RegisteredNetworkProvider {
	r.mu.RLock()
	out := make([]RegisteredNetworkProvider, 0, len(r.networkProviders))
	for _, p := range r.networkProviders {
		out = append(out, p)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

// NetworkProvider returns an active uplink by ref.
func (r *Registry) NetworkProvider(ref string) (RegisteredNetworkProvider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.networkProviders[ref]
	return p, ok
}

// sidecarNetworkProvider forwards attach and detach to a Sidecar and keeps it
// from being reclaimed as idle while any VM is attached: the uplink lives in
// that process, not in a call.
type sidecarNetworkProvider struct {
	sup   *SidecarSupervisor
	mu    sync.Mutex
	holds map[string]func()
}

func newSidecarNetworkProvider(sup *SidecarSupervisor) *sidecarNetworkProvider {
	return &sidecarNetworkProvider{sup: sup, holds: map[string]func(){}}
}

func networkHoldKey(ref pluginproto.VMRef) string {
	return strings.ToLower(ref.DriverID) + ":" + strings.ToLower(ref.Name)
}

func (p *sidecarNetworkProvider) Attach(ctx context.Context, req pluginproto.NetworkAttachParams) error {
	var res pluginproto.NetworkAttachResult
	if err := p.sup.Call(ctx, pluginproto.NetworkAttachMethod, req, &res); err != nil {
		return err
	}
	if !res.Listening {
		return errors.New("network provider did not report a listening socket")
	}
	key := networkHoldKey(req.Ref)
	p.mu.Lock()
	if p.holds[key] == nil {
		p.holds[key] = p.sup.Hold()
	}
	p.mu.Unlock()
	return nil
}

func (p *sidecarNetworkProvider) Detach(ctx context.Context, req pluginproto.NetworkDetachParams) error {
	key := networkHoldKey(req.Ref)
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
