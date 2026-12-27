package netuplink

import (
	"context"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/packetbridge"
)

// Bridges holds the Npcap bridges this process serves. The zero value is open.
type Bridges struct {
	mu      sync.Mutex
	open    map[string]*packetbridge.Bridge
	stopped bool
}

// Ensure returns the VM's bridge for cfg, replacing one with another setup.
func (b *Bridges) Ensure(name string, cfg packetbridge.Config) (*packetbridge.Bridge, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return nil, networkmsg.Error("plugin_disabled", nil)
	}
	if b.open == nil {
		b.open = map[string]*packetbridge.Bridge{}
	}
	if existing := b.open[name]; existing != nil {
		if sameBridge(existing.Config(), cfg) {
			return existing, nil
		}
		existing.Close()
		delete(b.open, name)
	}
	bridge, err := packetbridge.Open(cfg)
	if err != nil {
		return nil, err
	}
	b.open[name] = bridge
	return bridge, nil
}

func sameBridge(a, b packetbridge.Config) bool {
	guid := func(s string) string { return strings.ToLower(strings.Trim(strings.TrimSpace(s), "{}")) }
	return guid(a.AdapterGUID) == guid(b.AdapterGUID) &&
		a.Wireless != nil && b.Wireless != nil && *a.Wireless == *b.Wireless &&
		a.GuestMAC == b.GuestMAC &&
		driver.SameSocketPath(a.SocketPath, b.SocketPath) &&
		a.Port == b.Port && a.VMDir == b.VMDir && a.QEMUPath == b.QEMUPath
}

// Stop closes the VM's bridge, if any.
func (b *Bridges) Stop(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if bridge := b.open[name]; bridge != nil {
		bridge.Close()
	}
	delete(b.open, name)
}

// Close closes every bridge and refuses new ones until the next StartRestore.
func (b *Bridges) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	for _, bridge := range b.open {
		bridge.Close()
	}
	b.open = nil
}

// Stopped reports whether Close refused new bridges.
func (b *Bridges) Stopped() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopped
}

// StartRestore reopens the gate, runs restore and returns a function that
// cancels it and waits for it to finish.
func (b *Bridges) StartRestore(parent context.Context, restore func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	b.mu.Lock()
	b.stopped = false
	b.mu.Unlock()
	go func() {
		defer close(done)
		restore(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}
