// Package netuplink owns the host side of VM frame channels: the Npcap bridges
// this process serves and the plugin uplinks it asked Sidecars to serve.
//
// A VM in provider mode has one network card and one channel file. The
// controller keeps at most one listener on that file, accepts it only when it
// belongs to the provider's process, and leaves the guest offline whenever it
// cannot prove that. Nothing here falls back to another network.
package netuplink

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"github.com/Nwflower/reims-go/internal/plugin/uplink"
	"github.com/Nwflower/reims-go/internal/privsock"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const (
	attachTimeout  = 30 * time.Second
	detachTimeout  = 10 * time.Second
	cleanupTimeout = 30 * time.Second
	linkDownTime   = 2 * time.Second
)

// VM is one provider VM as the controller sees it. Socket is the host-derived
// channel file; Held means a failed switch left the guest offline on purpose.
type VM struct {
	Name, Provider, Socket, MAC string
	Held                        bool
}

type link struct {
	provider     uplink.Registered
	name, socket string
	// stale marks a link whose Sidecar exited. Its listener went with it.
	stale bool
}

// Controller tracks the uplinks this process attached. The zero value is ready
// to use.
type Controller struct {
	// LinkDown is how long a guest link stays down so it renews its lease.
	LinkDown time.Duration

	vms  KeyedLock // serializes attach, release, switch and restore per VM
	mu   sync.Mutex
	link map[string]link
	held map[string]bool
	sync syncState
}

func (c *Controller) get(key string) (link, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.link[key]
	return l, ok
}

func (c *Controller) put(key string, l link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.link == nil {
		c.link = map[string]link{}
	}
	c.link[key] = l
}

func (c *Controller) drop(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.link, key)
}

func (c *Controller) setHeld(key string, held bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held == nil {
		c.held = map[string]bool{}
	}
	if held {
		c.held[key] = true
	} else {
		delete(c.held, key)
	}
}

func (c *Controller) isHeld(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[key]
}

// socketUser names another VM whose link uses the channel file.
func (c *Controller) socketUser(socket, key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for other, l := range c.link {
		if other != key && driver.SameSocketPath(l.socket, socket) {
			return l.name, true
		}
	}
	return "", false
}

// Any reports whether some uplink is attached.
func (c *Controller) Any() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.link) > 0
}

// Served reports whether the provider ref serves the VM now.
func (c *Controller) Served(name, ref string) bool {
	key := keyOf(name)
	if c.isHeld(key) {
		return false
	}
	l, ok := c.get(key)
	return ok && !l.stale && l.provider.Ref == ref
}

// Held reports whether a failed switch keeps the VM offline.
func (c *Controller) Held(name string) bool { return c.isHeld(keyOf(name)) }

// MarkStale records that a plugin's Sidecar exited.
func (c *Controller) MarkStale(pluginID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, l := range c.link {
		if id, _, _ := uplink.ParseRef(l.provider.Ref); id == pluginID {
			l.stale = true
			c.link[key] = l
		}
	}
}

// Attach makes p serve the VM and verifies that p's process owns the listener.
// Any other uplink of the VM is released first; on failure nothing serves it.
func (c *Controller) Attach(ctx context.Context, vm VM, p uplink.Registered) error {
	defer c.vms.Lock(vm.Name)()
	if err := c.attach(ctx, vm, p); err != nil {
		return err
	}
	c.setHeld(keyOf(vm.Name), false)
	return nil
}

// Release detaches the VM's uplink, if one is attached, and verifies that
// nothing listens on its channel afterwards.
func (c *Controller) Release(ctx context.Context, name string) error {
	defer c.vms.Lock(name)()
	return c.release(ctx, keyOf(name))
}

func attachError(ref string, cause error) error {
	return networkmsg.Error("provider_attach", cause, "provider", ref)
}

// attach must run under the VM's lock.
func (c *Controller) attach(ctx context.Context, vm VM, p uplink.Registered) error {
	key := keyOf(vm.Name)
	if cur, ok := c.get(key); ok && (cur.stale || cur.provider.Ref != p.Ref || !driver.SameSocketPath(cur.socket, vm.Socket)) {
		if err := c.release(ctx, key); err != nil {
			return attachError(p.Ref, err)
		}
	}
	if other, used := c.socketUser(vm.Socket, key); used {
		return attachError(p.Ref, fmt.Errorf("%w by VM %s", privsock.ErrInUse, other))
	}
	if err := privsock.Prepare(vm.Socket); err != nil {
		return attachError(p.Ref, err)
	}
	if err := clearChannel(vm.Socket, p.Provider.OwnerPID()); err != nil {
		return attachError(p.Ref, err)
	}
	_, providerID, _ := uplink.ParseRef(p.Ref)
	callCtx, cancel := context.WithTimeout(ctx, attachTimeout)
	defer cancel()
	err := p.Provider.Attach(callCtx, pluginproto.NetworkAttachParams{
		ProviderID: providerID,
		Ref:        vmRef(vm.Name),
		Transport:  pluginproto.NetworkTransportQEMUStream,
		SocketPath: vm.Socket,
		GuestMAC:   strings.ToLower(vm.MAC),
	})
	if err == nil {
		err = verifyOwner(vm.Socket, p.Provider.OwnerPID())
	}
	if err != nil {
		// A timed out or misreporting provider may still have started to listen.
		// Keep the link while something does, so a later release retries.
		c.put(key, link{provider: p, name: vm.Name, socket: vm.Socket, stale: true})
		return attachError(p.Ref, errors.Join(err, c.release(ctx, key)))
	}
	c.put(key, link{provider: p, name: vm.Name, socket: vm.Socket})
	return nil
}

// release must run under the VM's lock. It keeps the link while a listener may
// remain, so no second uplink can be added next to it.
func (c *Controller) release(ctx context.Context, key string) error {
	cur, ok := c.get(key)
	if !ok {
		return nil
	}
	detachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachTimeout)
	defer cancel()
	_, providerID, _ := uplink.ParseRef(cur.provider.Ref)
	detachErr := cur.provider.Provider.Detach(detachCtx, pluginproto.NetworkDetachParams{ProviderID: providerID, Ref: vmRef(cur.name)})
	if err := silent(cur.socket); err != nil {
		return networkmsg.Error("provider_release", errors.Join(detachErr, err), "provider", cur.provider.Ref)
	}
	c.drop(key)
	if detachErr != nil {
		return networkmsg.Error("provider_release", detachErr, "provider", cur.provider.Ref)
	}
	return nil
}

func vmRef(name string) pluginproto.VMRef {
	return pluginproto.VMRef{DriverID: driver.BuiltinReimsMacOSDriverID, Name: name}
}

// clearChannel removes an abandoned socket. A listener of the provider itself
// stays, because attach is idempotent; any other listener is an error.
func clearChannel(socket string, owner int) error {
	pid, err := privsock.ListenerPID(socket)
	switch {
	case err == nil && owner > 0 && pid == owner:
		return nil
	case err == nil:
		return fmt.Errorf("%w by process %d", privsock.ErrInUse, pid)
	case !errors.Is(err, privsock.ErrNoListener):
		return err
	}
	return privsock.RemoveStale(socket)
}

func verifyOwner(socket string, owner int) error {
	pid, err := privsock.ListenerPID(socket)
	if err != nil {
		return err
	}
	if owner <= 0 || pid != owner {
		return fmt.Errorf("the channel is served by process %d, not by the plugin's process %d", pid, owner)
	}
	return nil
}

// silent succeeds only when it can prove nobody listens on socket.
func silent(socket string) error {
	pid, err := privsock.ListenerPID(socket)
	if err == nil {
		return fmt.Errorf("%w by process %d", privsock.ErrInUse, pid)
	}
	if errors.Is(err, privsock.ErrNoListener) {
		return nil
	}
	return err
}
