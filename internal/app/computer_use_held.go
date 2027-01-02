package app

import (
	"context"
	"errors"
	"time"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

// heldInputIdleTimeout bounds how long a plugin may leave a key or a pointer
// button held in a guest without touching that console again. A plugin that
// stops calling without releasing must not leave the guest stuck with a
// modifier down, so the record carries its own timer instead of waiting for the
// plugin's next call.
var heldInputIdleTimeout = 2 * time.Minute

// heldReleaseRetryTimeout is how long the host waits before trying a fallback
// release again. A release can fail while the VM is still running, for example
// while its console is busy, and a plugin that already exited will never make
// the next call that would otherwise retry it.
var heldReleaseRetryTimeout = 30 * time.Second

// heldReleaseTimeout bounds one fallback release, which runs while the plugin
// that held the input may already be gone.
const heldReleaseTimeout = 5 * time.Second

type heldInputs = vmuse.Held

func (a *App) noteHeldKey(id, key, code string, down bool, route ...consoleRoute) {
	noteInput(a, id, key, code, false, down, route)
}
func (a *App) noteHeldButton(id, key, name string, down bool, route ...consoleRoute) {
	noteInput(a, id, key, name, true, down, route)
}
func noteInput(a *App, id, key, name string, button, down bool, routes []consoleRoute) {
	var release vmuse.ReleaseOnly
	var b vmuse.Binding
	if len(routes) > 0 {
		b = routes[0].binding
	}
	if down && len(routes) > 0 && routes[0].kind == consoleRouteQMP {
		r := routes[0]
		service := a.computerUseInternalService()
		release = func(ctx context.Context, keys, buttons []string) error {
			if err := r.guard.Identity(); err != nil {
				return err
			}
			return service.ReleaseInputs(console.Bind(ctx, r.guard.Instance, r.guard.Identity), r.vm.Directory, keys, buttons)
		}
	}
	h := &a.hostAPI
	h.heldMu.Lock()

	if h.computerUseHeld == nil {
		h.computerUseHeld = vmuse.HeldMap{}
	}
	ledger := vmuse.HeldMap(h.computerUseHeld)
	retire := ledger.Note(id, key, name, button, down, release, b)
	ledger.Arm(id, key, heldInputIdleTimeout, a.releaseHeldGeneration)
	h.heldMu.Unlock()
	if retire != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()
		if err := retire(ctx); err != nil && !errors.Is(err, vmuse.ErrEnded) {
			a.emitLog("plugin", "release_unconfirmed: "+key)
		}
	}
}

// heldVMs lists the VMs one plugin currently holds input in.
func (a *App) heldVMs(pluginID string) map[string]bool {
	a.hostAPI.heldMu.Lock()
	defer a.hostAPI.heldMu.Unlock()
	out := map[string]bool{}
	for vmKey := range a.hostAPI.computerUseHeld[pluginID] {
		out[vmKey] = true
	}
	return out
}

func (a *App) dropHeld(id, key string, keys, buttons []string, instance ...vmuse.Binding) {
	a.dropHeldIfGeneration(id, key, keys, buttons, 0, instance...)
}

func (a *App) dropHeldIfGeneration(id, key string, keys, buttons []string, generation uint64, instance ...vmuse.Binding) bool {
	a.hostAPI.heldMu.Lock()
	defer a.hostAPI.heldMu.Unlock()
	ledger := vmuse.HeldMap(a.hostAPI.computerUseHeld)
	if len(instance) > 0 && !ledger[id][key].Matches(instance[0]) {
		return false
	}
	if !ledger.Drop(id, key, keys, buttons, generation) {
		return false
	}
	ledger.Arm(id, key, heldInputIdleTimeout, a.releaseHeldGeneration)
	return true
}
func (a *App) rearmHeld(id, key string, expected ...uint64) {
	a.hostAPI.heldMu.Lock()
	defer a.hostAPI.heldMu.Unlock()
	if r := a.hostAPI.computerUseHeld[id][key]; len(expected) > 0 && (r == nil || r.Generation != expected[0]) {
		return
	}
	vmuse.HeldMap(a.hostAPI.computerUseHeld).Arm(id, key, heldReleaseRetryTimeout, a.releaseHeldGeneration)
}
func (a *App) forgetHeld(id, key string) {
	a.hostAPI.heldMu.Lock()
	defer a.hostAPI.heldMu.Unlock()
	vmuse.HeldMap(a.hostAPI.computerUseHeld).Forget(id, key)
}

// heldConsoleRoute resolves the console a held release has to go through. It
// reports false when the VM is gone or not running, because then nothing can
// be held in it.
func (a *App) heldConsoleRoute(vmKey string) (consoleRoute, bool) {
	ref, ok := driver.ParseVMRef(vmKey)
	if !ok {
		return consoleRoute{}, false
	}
	vm, err := a.resolveVMInfo(ref.DriverID, ref.Name)
	if err != nil {
		return consoleRoute{}, false
	}
	current, ok := a.polledVMForDriver(vm.DriverID, vm.Name)
	if !ok || current.State != "running" {
		return consoleRoute{}, false
	}
	if vm.Directory == "" {
		vm.Directory = current.Dir
	}
	route, err := a.resolveConsoleRoute(vm)
	if err != nil {
		return consoleRoute{}, false
	}
	route.vm = vm
	return route, true
}

// For QMP, an unknown identity must never fall through to a fresh route.
func (a *App) releaseHeldForVM(id, key string) { a.releaseHeldGeneration(id, key, 0) }
func (a *App) releaseHeldGeneration(id, key string, expected uint64) {
	a.hostAPI.heldMu.Lock()
	r := a.hostAPI.computerUseHeld[id][key]
	if r == nil || expected != 0 && r.Generation != expected {
		a.hostAPI.heldMu.Unlock()
		return
	}
	release := r.Release
	keys, buttons, gen := vmuse.HeldMap(a.hostAPI.computerUseHeld).Snapshot(id, key)
	a.hostAPI.heldMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), heldReleaseTimeout)
	defer cancel()
	var err error
	if release != nil {
		err = release(ctx, keys, buttons)
	} else if route, ok := a.heldConsoleRoute(key); ok && route.kind == consoleRouteDriver {
		err = a.consoleRelease(ctx, route, keys, buttons)
	}
	if err != nil && !errors.Is(err, vmuse.ErrEnded) {
		a.emitLog("plugin", "release_unconfirmed: "+key)
		a.rearmHeld(id, key, gen)
		return
	}
	a.dropHeldIfGeneration(id, key, keys, buttons, gen)
}

// releaseHeldForPlugin lifts everything one plugin holds in any VM.
func (a *App) releaseHeldForPlugin(pluginID string) {
	for vmKey := range a.heldVMs(pluginID) {
		a.releaseHeldForVM(pluginID, vmKey)
	}
}
