// Package guestlink coordinates the persisted VM policy and live transport.
// Callers hold the library lease and per-VM configuration lock for mutations.
package guestlink

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/privsock"
)

type State struct {
	DesiredEnabled, EffectiveEnabled bool
	PolicyGen, InstanceGen           uint64
}

// Each observation takes a ticket before querying the VM. Only the target
// VM's exit watermark invalidates that ticket. Runtime.Mutex also protects
// configuration and publication, so checking and committing are indivisible.
var exits atomic.Uint64

func Observation() uint64 { return exits.Load() }

type Runtime struct {
	sync.Mutex
	lastExit  uint64
	exiting   int
	disabling bool
}

// SetDisabling fences refreshes before a provisional revocation is written.
// The caller serializes settings changes separately. Do not hold the VM lock
// across the synchronous settings callback, which updates the VM itself.
func (r *Runtime) SetDisabling(active bool) {
	r.Lock()
	r.disabling = active
	r.Unlock()
}

// CanRestore is checked under the same VM lock as publication. During exit
// only an existing lifetime may refresh its configuration.
func (r *Runtime) CanRestore(observation uint64, s *guesttools.Server, key string) bool {
	return !r.disabling && observation >= r.lastExit && (r.exiting == 0 || s != nil && s.HasVM(key))
}

// OnExit closes first-registration admission even if the process has no
// receipt yet. Each attempt releases its own hold, including failed stops.
func (r *Runtime) OnExit(s *guesttools.Server, key string) func(bool) {
	r.Lock()
	r.exiting++
	var id uint64
	if s != nil {
		_, id = s.Instance(key)
	}
	r.Unlock()
	var finished bool
	return func(success bool) {
		r.Lock()
		defer r.Unlock()
		if finished {
			return
		}
		finished = true
		r.exiting--
		if !success {
			return
		}
		r.lastExit = exits.Add(1)
		if s != nil {
			s.UnregisterVMIfInstance(key, id)
		}
	}
}

func (r *Runtime) retireStopped(s *guesttools.Server, key string, id uint64, stopped func(time.Time) bool, since time.Time) bool {
	if r != nil {
		r.Lock()
		defer r.Unlock()
	}
	if !stopped(since) || !s.UnregisterVMIfInstance(key, id) {
		return false
	}
	if r != nil {
		r.lastExit = exits.Add(1)
	}
	return true
}

func WindowEnv(s *guesttools.Server, c guesttools.VMConfig, unicodeInput, windowDrop bool) []string {
	var env []string
	if unicodeInput {
		env = append(env, fmt.Sprintf("REIMS_GO_INPUT_URL=http://127.0.0.1:%d/v1/host-text", c.Port), "REIMS_GO_INPUT_TOKEN="+c.Token)
	}
	if windowDrop {
		if token := s.HostDropToken(c.DriverID, c.VMName); token != "" {
			env = append(env, fmt.Sprintf("REIMS_GO_DROP_URL=http://127.0.0.1:%d/v1/host-drop", c.Port), "REIMS_GO_DROP_TOKEN="+token)
		}
	}
	return env
}

// Effective state is never trusted from disk after a restart.
func Status(s *guesttools.Server, c guesttools.VMConfig) State {
	st := State{DesiredEnabled: c.IntegrationAllowed(), PolicyGen: c.PolicyGen, InstanceGen: c.InstanceGen}
	if s != nil && st.DesiredEnabled {
		st.EffectiveEnabled = s.Effective(c)
	}
	return st
}

// Configure migrates existing credentials in place. Only an explicit choice
// or an already attached installer can enable an otherwise unconfigured VM.
func Configure(s *guesttools.Server, dir, name string, mounted bool, choice *bool) (guesttools.VMConfig, error) {
	c, found, err := guesttools.ReadVMConfigStrict(dir)
	if err != nil {
		return c, err
	}
	if !found {
		c.PreventSleep = true
		if choice == nil {
			choice = &mounted
		}
	}
	return Apply(s, dir, name, c, choice)
}

// Enable is reserved for a new explicit user action. A saved plugin
// preference alone cannot revive a credential revoked after an endpoint loss.
func Enable(s *guesttools.Server, dir, name string) (guesttools.VMConfig, error) {
	c, _, err := guesttools.ReadVMConfigStrict(dir)
	if err != nil {
		return c, err
	}
	if c.NeedsReinstall {
		c.NeedsReinstall = false
		return Apply(s, dir, name, c, new(true))
	}
	return Configure(s, dir, name, false, new(true))
}

// Stage selects a real offline endpoint before writing either installer.
func Stage(s *guesttools.Server, dir, name, shared string, preferred int) (guesttools.VMConfig, error) {
	c, err := Enable(s, dir, name)
	if err != nil {
		return c, err
	}
	port, err := guesttools.InstallationPort(s, c, preferred)
	if err != nil {
		return c, err
	}
	// The caller commits this endpoint only after building the image.
	if shared != "" {
		c.SharedDir = shared
	}
	c.Port, c.InstalledPort = port, port
	return c, nil
}

// CommitStage pins the probed endpoint after image creation. Like Stage,
// the caller holds the VM configuration lock across the operation.
func CommitStage(dir string, staged guesttools.VMConfig) error {
	c, found, err := guesttools.ReadVMConfigStrict(dir)
	if err != nil {
		return err
	}
	if !found || !c.IntegrationAllowed() || c.Token != staged.Token || c.PolicyGen != staged.PolicyGen {
		return guesttools.ErrIntegrationDisabled
	}
	if c.InstalledPort != 0 && c.InstalledPort != staged.Port {
		return guesttools.ErrEndpointChanged
	}
	_, err = guesttools.LoadOrCreateVMConfig(dir, staged.VMName, staged.SharedDir, staged.Port)
	return err
}

// PrepareCold retires any old process that inventory hasn't observed exiting.
func PrepareCold(s *guesttools.Server, dir, name, shared string, port int, c guesttools.VMConfig) (guesttools.VMConfig, error) {
	key := driver.NewVMRef(c.DriverID, name).Key()
	_, id := s.Instance(key)
	s.UnregisterVMIfInstance(key, id)
	return Prepare(s, dir, name, shared, port, c)
}

func advanceCreation(s *guesttools.Server, c *guesttools.VMConfig) bool {
	if s == nil {
		return false
	}
	floor := s.CreationFloor(driver.NewVMRef(c.DriverID, c.VMName).Key())
	if floor == 0 || c.PolicyGen > floor {
		return false
	}
	c.PolicyGen = floor + 1
	return true
}

func Apply(s *guesttools.Server, dir, name string, c guesttools.VMConfig, choice *bool) (guesttools.VMConfig, error) {
	enabled := c.IntegrationAllowed()
	if choice != nil {
		enabled = *choice
	}
	if c.NeedsReinstall && enabled {
		return c, guesttools.ErrEndpointChanged
	}
	var err error
	renamed := c.VMName != name
	c.VMName = name
	changed := c.IntegrationEnabled == nil || *c.IntegrationEnabled != enabled || c.PolicyGen == 0
	c.SetIntegration(enabled)
	changed = advanceCreation(s, &c) || changed
	if !enabled && s != nil {
		s.Revoke(driver.NewVMRef(c.DriverID, name).Key(), c.PolicyGen)
	}
	if renamed || changed {
		err = guesttools.SaveVMConfig(dir, c)
	}
	return c, err
}

// Prepare reserves a durable instance generation before enabling any route.
// Configuration refreshes within the same instance retain its identity.
func Prepare(s *guesttools.Server, dir, name, shared string, port int, c guesttools.VMConfig) (guesttools.VMConfig, error) {
	if !c.IntegrationAllowed() {
		return c, guesttools.ErrIntegrationDisabled
	}
	if c.InstalledPort != 0 {
		port = c.InstalledPort
	}
	changed := c.IntegrationEnabled == nil || c.VMName != name || c.Port != port
	c.SetIntegration(true)
	c.VMName = name
	changed = advanceCreation(s, &c) || changed
	if shared != "" && shared != c.SharedDir {
		c.SharedDir = shared
		changed = true
	}
	if !s.HasVM(driver.NewVMRef(c.DriverID, name).Key()) {
		c.InstanceGen++
		changed = true
	}
	if changed {
		if err := guesttools.SaveVMConfig(dir, c); err != nil {
			return c, err
		}
	}
	// Only publish a proposed endpoint to memory until the bind succeeds.
	c.Port = port
	return c, nil
}

// Publish records the actual bound port, including ephemeral fallbacks.
// The live snapshot includes validated mounts that are never serialized.
func Publish(s *guesttools.Server, dir string, c *guesttools.VMConfig, live guesttools.VMConfig, runtime *Runtime, stopped func(time.Time) bool) (uint64, error) {
	key := driver.NewVMRef(c.DriverID, c.VMName).Key()
	before, _ := s.Instance(key)
	port, gen, err := s.RegisterWithReceipt(live, true)
	if errors.Is(err, guesttools.ErrEndpointChanged) {
		c.SetIntegration(false)
		c.NeedsReinstall = true
		s.Revoke(key, c.PolicyGen)
		return 0, errors.Join(err, guesttools.SaveVMConfig(dir, *c))
	}
	if err != nil {
		return 0, err
	}
	if port != c.Port || c.InstalledPort == 0 {
		c.Port, c.InstalledPort = port, port
		if err := guesttools.SaveVMConfig(dir, *c); err != nil {
			s.UnregisterVMIfInstance(key, gen)
			return 0, err
		}
	}
	life, _ := s.Instance(key)
	if stopped != nil && life != nil && before != life {
		// Consume the existing inventory poll, including failed starts and exits
		// outside the desktop. Never issue a second inventory request.
		since := time.Now()
		go func() {
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-life.Done():
					return
				case <-ticker.C:
					if runtime.retireStopped(s, key, gen, stopped, since) {
						return
					}
				}
			}
		}()
	}
	return gen, nil
}

func Port(s *guesttools.Server) int {
	if p := s.Port(); p > 0 {
		return p
	}
	return guesttools.DefaultPort
}

// PrepareManagement preserves the endpoint pair sealed in a suspended VM.
func PrepareManagement(s *guesttools.Server, c guesttools.VMConfig, dir, temp, qemu string, suspended bool) (guesttools.VMConfig, error) {
	if !c.IntegrationAllowed() {
		return c, guesttools.ErrIntegrationDisabled
	}
	old := c
	if !suspended {
		c.ManagementOutSock = privsock.VMSocketPath(dir, temp, c.VMName, "gt-out.sock")
		c.ManagementInSock = privsock.VMSocketPath(dir, temp, c.VMName, "gt-in.sock")
		c.ManagementOutPort, c.ManagementInPort = 0, 0
	}
	c.VMDir, c.QEMUPath = dir, qemu
	c, err := s.EnsureManagementNetwork(c)
	if err == nil && (old.ManagementOutPort != c.ManagementOutPort || old.ManagementInPort != c.ManagementInPort || old.ManagementOutSock != c.ManagementOutSock || old.ManagementInSock != c.ManagementInSock) {
		saved := c
		if saved.InstalledPort == 0 {
			saved.Port = 0
		}
		err = guesttools.SaveVMConfig(dir, saved)
	}
	return c, err
}
