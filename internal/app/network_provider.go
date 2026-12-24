package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// A VM in provider mode has one network card. Its frames go over the bridge's
// AF_UNIX channel to a plugin that declared contributes.networkProviders. The
// built-in network stays off, and Guest Tools gets no management card, so the
// plugin is the guest's only path. A missing or failed provider leaves the
// guest offline; nothing falls back to another network.

const (
	providerAttachTimeout = 30 * time.Second
	providerDetachTimeout = 5 * time.Second
	providerSyncTimeout   = 2 * time.Minute
)

// providerRetryDelay spaces the passes that retry a failed attach: 5 s
// doubling to 80 s, about two and a half minutes in all. Later registry
// changes, a Sidecar exit or the repair action in network settings try again
// after that.
func providerRetryDelay(attempt int) (time.Duration, bool) {
	if attempt < 0 || attempt >= 5 {
		return 0, false
	}
	return (5 * time.Second) << attempt, true
}

// NetworkProviderInfo is one plugin uplink a VM can use as its network.
type NetworkProviderInfo struct {
	Ref         string `json:"ref"`
	PluginID    string `json:"plugin_id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// providerVM is a running VM in provider mode as the provider flows see it.
// The guest's native glue builds it; err reports a channel it could not read.
type providerVM struct {
	name, dir, provider string
	sock, mac, netdev   string
	err                 error
}

type providerLink struct {
	provider string
	socket   string
	// stale marks a link whose Sidecar exited. The plugin no longer listens,
	// so the next sync attaches it again.
	stale bool
}

// providerLinks remembers which VMs the host asked a plugin to serve. A
// detach bumps the VM's epoch, so an attach that raced it undoes itself.
// Zero-value safe.
type providerLinks struct {
	mu      sync.Mutex
	links   map[string]providerLink
	epochs  map[string]uint64
	syncing bool
	again   bool
	wake    chan struct{}
}

// ListNetworkProviders lists the plugin uplinks a VM can use.
func (a *App) ListNetworkProviders() []NetworkProviderInfo {
	out := []NetworkProviderInfo{}
	loc := string(a.locale())
	for _, p := range a.registeredNetworkProviders() {
		out = append(out, NetworkProviderInfo{
			Ref:         p.Ref,
			PluginID:    p.Contribution.PluginID,
			Title:       p.Contribution.Title.Get(loc),
			Description: p.Contribution.Description.Get(loc),
		})
	}
	return out
}

func (a *App) registeredNetworkProviders() []plugin.RegisteredNetworkProvider {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil {
		return nil
	}
	return mgr.Registry().NetworkProviders()
}

// requireNetworkProvider resolves an active provider by ref.
func (a *App) requireNetworkProvider(ref string) (plugin.RegisteredNetworkProvider, error) {
	if _, _, ok := plugin.ParseNetworkProviderRef(ref); !ok {
		return plugin.RegisteredNetworkProvider{}, networkmsg.Error("provider_invalid", nil)
	}
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr != nil {
		if p, ok := mgr.Registry().NetworkProvider(ref); ok {
			return p, nil
		}
	}
	return plugin.RegisteredNetworkProvider{}, networkmsg.Error("provider_unavailable", nil, "provider", ref)
}

func providerVMRef(name string) pluginproto.VMRef {
	return pluginproto.VMRef{DriverID: driver.BuiltinReimsMacOSDriverID, Name: name}
}

func providerID(ref string) string {
	_, id, _ := plugin.ParseNetworkProviderRef(ref)
	return id
}

func providerPluginID(ref string) string {
	id, _, _ := plugin.ParseNetworkProviderRef(ref)
	return id
}

func (l *providerLinks) get(key string) (providerLink, uint64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	link, ok := l.links[key]
	return link, l.epochs[key], ok
}

// take removes a link and bumps the VM's epoch.
func (l *providerLinks) take(key string) (providerLink, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	link, ok := l.links[key]
	delete(l.links, key)
	if l.epochs == nil {
		l.epochs = map[string]uint64{}
	}
	l.epochs[key]++
	return link, ok
}

// put records a link unless a detach ran since epoch was read.
func (l *providerLinks) put(key string, epoch uint64, link providerLink) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.epochs[key] != epoch {
		return false
	}
	if l.links == nil {
		l.links = map[string]providerLink{}
	}
	l.links[key] = link
	return true
}

func (l *providerLinks) any() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.links) > 0
}

func (l *providerLinks) markStale(pluginID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, link := range l.links {
		if providerPluginID(link.provider) == pluginID {
			link.stale = true
			l.links[key] = link
		}
	}
}

// attachProviderNetwork asks the provider to listen on sock for the VM. A VM
// served by another provider is released first, because two listeners can
// not share the channel file.
func (a *App) attachProviderNetwork(ctx context.Context, name, ref, sock, mac string) error {
	p, err := a.requireNetworkProvider(ref)
	if err != nil {
		return err
	}
	key := vmKey(name)
	link, epoch, linked := a.net.providers.get(key)
	if linked && link.provider != ref {
		a.detachProviderNetwork(name)
		_, epoch, linked = a.net.providers.get(key)
	}
	if !linked {
		// Only a listener this host attached may own the file. Anything else
		// there was left by a previous run.
		if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
			return networkmsg.Error("packet_loopback", err)
		}
		if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
			return networkmsg.Error("packet_loopback", err)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, providerAttachTimeout)
	defer cancel()
	req := pluginproto.NetworkAttachParams{
		ProviderID: providerID(ref),
		Ref:        providerVMRef(name),
		Transport:  pluginproto.NetworkTransportQEMUStream,
		SocketPath: sock,
		GuestMAC:   strings.ToLower(mac),
	}
	if err := p.Provider.Attach(callCtx, req); err != nil {
		return networkmsg.Error("provider_attach", err, "provider", ref)
	}
	if _, err := os.Lstat(sock); err != nil {
		a.detachProvider(p, name)
		return networkmsg.Error("provider_attach", err, "provider", ref)
	}
	if !a.net.providers.put(key, epoch, providerLink{provider: ref, socket: sock}) {
		// The VM stopped while the provider was attaching it.
		a.detachProvider(p, name)
		return networkmsg.Error("provider_attach", errors.New("the VM was stopped during attach"), "provider", ref)
	}
	return nil
}

// detachProviderNetwork releases the VM's provider, if the host attached one.
func (a *App) detachProviderNetwork(name string) {
	link, ok := a.net.providers.take(vmKey(name))
	if !ok {
		return
	}
	if p, err := a.requireNetworkProvider(link.provider); err == nil {
		a.detachProvider(p, name)
	}
}

func (a *App) detachProvider(p plugin.RegisteredNetworkProvider, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), providerDetachTimeout)
	defer cancel()
	req := pluginproto.NetworkDetachParams{ProviderID: p.Contribution.ID, Ref: providerVMRef(name)}
	if err := p.Provider.Detach(ctx, req); err != nil {
		a.emitVMLog(name, networkmsg.Text(a.locale(), "log.provider_detach_failed")+" "+err.Error())
	}
}

// switchProviderNetwork moves a running VM to the provider ref, or attaches
// the same one again. The card and its channel file stay; only the listener
// changes, and a link cycle makes the guest renew its lease. commit saves the
// new choice once the provider listens; on failure the old one is restored.
func (a *App) switchProviderNetwork(ctx context.Context, vm providerVM, ref string, commit func() error) error {
	if vm.err != nil {
		return vm.err
	}
	q, err := qmp.Dial(ctx, "unix", qmp.SocketPath(vm.dir))
	if err != nil {
		return networkmsg.Error("link_refresh", err)
	}
	defer q.Close()
	restore := func(cause error) error {
		if vm.provider == "" || vm.provider == ref {
			return cause
		}
		return errors.Join(cause, a.attachProviderNetwork(ctx, vm.name, vm.provider, vm.sock, vm.mac))
	}
	if err := a.attachProviderNetwork(ctx, vm.name, ref, vm.sock, vm.mac); err != nil {
		return restore(err)
	}
	if err := commit(); err != nil {
		return restore(err)
	}
	if err := qmp.CycleLink(ctx, q, vm.netdev, 2*time.Second); err != nil {
		return networkmsg.Error("link_refresh", err)
	}
	a.emitVMLog(vm.name, networkmsg.Text(a.locale(), "log.provider_switched"))
	return nil
}

// describeProviderNetwork adds the active providers and the state of the VM's
// provider to its network settings. provider is the VM's recorded uplink, ""
// for none; active reports whether its configuration is in provider mode.
func (a *App) describeProviderNetwork(result *VMNetworkSettings, name, provider string, active bool) {
	result.Providers = a.ListNetworkProviders()
	if provider == "" {
		return
	}
	result.Provider = provider
	result.ProviderTitle = provider
	for _, p := range result.Providers {
		if p.Ref == provider {
			result.ProviderTitle = p.Title
		}
	}
	if !active {
		result.Ready = false
		result.Notes = append(result.Notes, networkmsg.Summary(networkmsg.Error("provider_conflict", nil), a.locale()))
		return
	}
	if _, err := a.requireNetworkProvider(provider); err != nil {
		result.Ready = false
		result.Notes = append(result.Notes, networkmsg.Summary(err, a.locale()))
		return
	}
	if result.Running {
		link, _, ok := a.net.providers.get(vmKey(name))
		result.Ready = result.Ready && ok && !link.stale && link.provider == provider
	}
}

// requestProviderSync attaches running provider VMs again after the plugin
// registry changed or a provider's Sidecar exited. Requests that arrive during
// a pass run one more pass. A pass that could not attach a VM, for example
// while its Sidecar backs off after a crash, is retried on a bounded schedule.
func (a *App) requestProviderSync(exitedPlugin string) {
	l := &a.net.providers
	if exitedPlugin != "" {
		l.markStale(exitedPlugin)
	}
	l.mu.Lock()
	if l.syncing {
		l.again = true
		l.mu.Unlock()
		l.poke()
		return
	}
	l.syncing = true
	l.mu.Unlock()
	go a.runProviderSync(a.syncProviderNetworks, providerRetryDelay)
}

func (a *App) runProviderSync(pass func(context.Context) bool, delay func(int) (time.Duration, bool)) {
	l := &a.net.providers
	retry := 0
	for {
		ctx, cancel := context.WithTimeout(context.Background(), providerSyncTimeout)
		failed := pass(ctx)
		cancel()
		wait, retryLeft := delay(retry)
		l.mu.Lock()
		again := l.again
		l.again = false
		if !again && (!failed || !retryLeft) {
			l.syncing = false
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		if again {
			retry = 0
			continue
		}
		l.waitPoke(wait)
		retry++
	}
}

// poke wakes a sync that waits to retry, so a new request runs at once.
func (l *providerLinks) poke() {
	l.mu.Lock()
	if l.wake == nil {
		l.wake = make(chan struct{}, 1)
	}
	wake := l.wake
	l.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (l *providerLinks) waitPoke(d time.Duration) {
	l.mu.Lock()
	if l.wake == nil {
		l.wake = make(chan struct{}, 1)
	}
	wake := l.wake
	l.mu.Unlock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-wake:
	}
}

// syncProviderNetworks reports whether a provider VM could not be attached
// and is worth another pass.
func (a *App) syncProviderNetworks(ctx context.Context) bool {
	if !a.dataRootUsable() || (len(a.registeredNetworkProviders()) == 0 && !a.net.providers.any()) {
		return false
	}
	failed := false
	for _, vm := range a.runningProviderVMs(ctx) {
		if ctx.Err() != nil {
			return true
		}
		if !a.syncProviderVM(ctx, vm) {
			failed = true
		}
	}
	return failed
}

// syncProviderVM reports false when an active provider failed to attach the
// VM. A missing provider or an unreadable channel is not retried: the first
// comes back through the registry, the second needs a cold start.
func (a *App) syncProviderVM(ctx context.Context, vm providerVM) bool {
	key := vmKey(vm.name)
	loc := a.locale()
	if _, err := a.requireNetworkProvider(vm.provider); err != nil {
		if _, had := a.net.providers.take(key); had {
			a.emitVMLog(vm.name, networkmsg.Text(loc, "log.provider_lost"))
		}
		return true
	}
	link, _, linked := a.net.providers.get(key)
	if linked && !link.stale && link.provider == vm.provider {
		return true
	}
	if linked && link.stale {
		// The Sidecar that served the link is gone; its listener went with it.
		// A link to another provider is released by the attach below.
		a.net.providers.take(key)
	}
	if vm.err != nil {
		a.emitVMLog(vm.name, networkmsg.Text(loc, "log.provider_restore_failed")+" "+networkmsg.Localize(vm.err, loc).Error())
		return true
	}
	if err := a.attachProviderNetwork(ctx, vm.name, vm.provider, vm.sock, vm.mac); err != nil {
		a.emitVMLog(vm.name, networkmsg.Text(loc, "log.provider_restore_failed")+" "+networkmsg.Localize(err, loc).Error())
		return false
	}
	if q, err := qmp.Dial(ctx, "unix", qmp.SocketPath(vm.dir)); err == nil {
		_ = qmp.CycleLink(ctx, q, vm.netdev, 2*time.Second)
		_ = q.Close()
	}
	a.emitVMLog(vm.name, networkmsg.Text(loc, "log.provider_restored"))
	return true
}
