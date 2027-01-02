package vmuse

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/syncutil"
)

// Scope is supplied by the host. A Root owns exactly one data directory
// generation. Inventory/lifecycle and runtime changes fence older reads.
type Scope struct {
	Revision, ConsoleGen uint64
	Runtime              string
	Service              any
}

type Process struct{ processid.Identity }

func Identify(pid int) (Process, error) {
	if pid <= 0 || int(uint32(pid)) != pid {
		return Process{}, errors.New("invalid VM process")
	}
	id, err := processIdentity(uint32(pid))
	if err != nil {
		return Process{}, err
	}
	p := Process{id}
	return p, p.Check()
}
func (p Process) Check() error {
	alive, err := p.Alive()
	if err != nil {
		return err
	}
	if !alive {
		return ErrEnded
	}
	return nil
}

type Binding struct {
	Process
	Scope       Scope
	Directory   string
	dir, config os.FileInfo
	Token       string
	display     *displayState
}

// Open handles force Windows to capture the file ID now, before a possible
// delete and replacement at the same path.
func stat(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}
func BindLive(row driver.VMListItem, scope Scope) (Binding, error) {
	b, err := bind(row, scope, false)
	if err == nil {
		b.Token = rand.Text()
		b.display = new(displayState)
	}
	return b, err
}

func bind(row driver.VMListItem, scope Scope, withConfig bool) (Binding, error) {
	b := Binding{Directory: row.Dir, Scope: scope}
	var err error
	if b.Process, err = Identify(row.RunningPID()); err != nil {
		return b, err
	}
	if row.Dir == "" {
		return b, errors.New("VM directory missing")
	}
	if b.dir, err = stat(row.Dir); err != nil {
		return b, err
	}
	if !withConfig {
		return b, nil
	}
	b.config, err = stat(filepath.Join(row.Dir, "vm.toml"))
	if err == nil && !b.config.Mode().IsRegular() {
		err = errors.New("invalid vm.toml")
	}
	return b, err
}
func (b Binding) sameConsole(c Binding) bool {
	return b.Process == c.Process && b.Scope == c.Scope && b.Directory == c.Directory && os.SameFile(b.dir, c.dir)
}
func sameConfig(a, b os.FileInfo) bool {
	return a == nil && b == nil || a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
func (b Binding) matches(c Binding) bool { return b.sameConsole(c) && sameConfig(b.config, c.config) }

// Cleanup may only release the original process's inputs. A configuration
// edit invalidates ordinary operations without changing the running console.
func (b Binding) CheckRelease(row driver.VMListItem, scope Scope) error {
	b.config = nil
	return b.Check(row, scope)
}
func (b Binding) CheckConfig() error {
	if b.config == nil {
		return nil
	}
	info, err := stat(filepath.Join(b.Directory, "vm.toml"))
	if err != nil || !sameConfig(b.config, info) {
		return errors.New("VM configuration changed")
	}
	return nil
}
func (b Binding) Check(row driver.VMListItem, scope Scope) error {
	now, err := bind(row, scope, b.config != nil)
	if err != nil || b.Process != now.Process {
		if ended := b.Process.Check(); ended != nil {
			return ended
		}
	}
	if err != nil || !b.matches(now) {
		return errors.New("VM instance or configuration changed")
	}
	return nil
}

type cached struct {
	Binding
	metadata any
	phase    string
}
type Cache struct {
	locks   syncutil.KeyedMutex
	mu      sync.Mutex
	entries map[string]cached
	order   uint64
}

// Canonical only accepts a unique match from the current complete inventory.
// A collision or missing row goes back through the router's authoritative path.
func (c *Cache) Canonical(name string, rows []driver.VMListItem, order uint64) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if order == 0 || order < c.order {
		return ""
	}
	c.order = order
	var match string
	for _, row := range rows {
		if !strings.EqualFold(name, row.Name) {
			continue
		}
		if match != "" {
			return ""
		}
		match = driver.NewVMRef(row.DriverID, row.Name).Key()
	}
	return match
}

// Resolve serializes misses by canonical reference, then rechecks the stamp
// on both sides of Show. No grant, live phase or readiness is cached here.
// T is the host's static metadata, kept opaque to avoid importing the driver
// registry from the RPC and console tracing layer.
func Resolve[T any](ctx context.Context, c *Cache, key string, row driver.VMListItem, scope Scope, current func() bool, load func() (T, error)) (T, Binding, error) {
	var zero T
	unlock, err := c.locks.Acquire(ctx, key)
	if err != nil {
		return zero, Binding{}, err
	}
	defer unlock()
	if !current() {
		return zero, Binding{}, context.Canceled
	}
	b, err := bind(row, scope, true)
	if err != nil {
		vm, loadErr := load()
		return vm, Binding{}, loadErr
	}
	c.mu.Lock()
	old, ok := c.entries[key]
	c.mu.Unlock()
	if ok && old.phase == row.Phase && b.matches(old.Binding) {
		if vm, ok := old.metadata.(T); ok && current() {
			return vm, old.Binding, nil
		}
	}
	vm, err := load()
	if err != nil {
		return zero, Binding{}, err
	}
	if err = b.Check(row, scope); err != nil {
		return zero, Binding{}, err
	}
	if !current() || ctx.Err() != nil {
		return zero, Binding{}, context.Canceled
	}
	b.Token = rand.Text()
	b.display = new(displayState)
	c.mu.Lock()
	if c.entries == nil || len(c.entries) >= 256 {
		c.entries = make(map[string]cached)
	}
	c.entries[key] = cached{b, vm, row.Phase}
	c.mu.Unlock()
	return vm, b, nil
}

// A failed release fences automatic input for that process even if a new
// plugin, console connection or inventory revision is used.
var blocked sync.Map

func (p Process) Block() { blocked.Store(p, true) }
func (p Process) Writable() error {
	if _, ok := blocked.Load(p); ok {
		return errors.New("input blocked: release_unconfirmed")
	}
	return nil
}

// Calls tracks active operations separately from the durable session so
// pausing cancels in-flight work without canceling a later resume.
type Calls struct {
	mu     sync.Mutex
	active map[string]map[*context.CancelFunc]bool
}

func (c *Calls) Start(ctx context.Context, key string, session context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := func() bool { return false }
	if session != nil {
		stop = context.AfterFunc(session, cancel)
		if session.Err() != nil {
			cancel()
		}
	}
	c.mu.Lock()
	if c.active == nil {
		c.active = make(map[string]map[*context.CancelFunc]bool)
	}
	if c.active[key] == nil {
		c.active[key] = make(map[*context.CancelFunc]bool)
	}
	c.active[key][&cancel] = true
	c.mu.Unlock()
	return ctx, func() {
		stop()
		cancel()
		c.mu.Lock()
		delete(c.active[key], &cancel)
		if len(c.active[key]) == 0 {
			delete(c.active, key)
		}
		c.mu.Unlock()
	}
}
func (c *Calls) Cancel(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for cancel := range c.active[key] {
		(*cancel)()
	}
}

// Reconcile evicts stopped, removed and replaced VMs on publication.
func (c *Cache) Reconcile(live map[string]driver.VMListItem) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, b := range c.entries {
		row := live[key]
		if row.RunningPID() != int(b.PID) || row.Dir != b.Directory {
			delete(c.entries, key)
		}
	}
}
