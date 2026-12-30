package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

type hotDriver struct {
	stubMacOSRecoveryDriver
	shows   atomic.Int32
	omitPID bool
	onShow  func(context.Context)
	onList  func(context.Context) error
	listPID atomic.Int64
	reg     *plugin.Registry
}

func (d *hotDriver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	d.shows.Add(1)
	if d.onShow != nil {
		d.onShow(ctx)
	}
	vm, err := d.stubMacOSRecoveryDriver.Show(ctx, name)
	if d.omitPID {
		vm.PID = nil
	}
	return vm, err
}

func (d *hotDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	if d.onList != nil {
		if err := d.onList(ctx); err != nil {
			return nil, err
		}
	}
	rows, err := d.stubMacOSRecoveryDriver.List(ctx)
	if pid := d.listPID.Load(); pid != 0 {
		rows[0].PID = new(int(pid))
	}
	return rows, err
}

type hotFixture struct {
	*App
	mgr       *plugin.Manager
	driver    *hotDriver
	api       map[string]plugin.RPCRequestHandler
	input     chan struct{}
	commands  atomic.Int32
	probes    atomic.Int32
	requests  atomic.Int32
	lastInput atomic.Value
}

func newHotFixture(t *testing.T, perms ...string) *hotFixture {
	t.Helper()
	a, mgr := newHostContractEnv(t, plugin.Manifest{Permissions: perms})
	dir := socketdir.New(t)
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("name='demo'"), 0600); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	d := &hotDriver{}
	d.vm = driver.VMInfo{DriverID: d.ID(), Name: "demo", Directory: dir, Phase: "normal", State: "running", PID: &pid, Capabilities: d.Capabilities()}
	reg, router := registerTestDriver(t, d.ID(), d)
	d.reg = reg
	a.driverRouter = router
	a.lifecycleSvc = lifecycle.New(reg, router, nil)
	a.pollWake = make(chan struct{}, 1)
	a.grantEphemeralVMAccess(hostContractPlugin, d.vm.Ref().Key())
	sock := qmp.SocketPath(dir)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	m := console.NewManagerWithResolver(func(context.Context, string) string { return sock })
	t.Cleanup(m.Close)
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.console.service", Version: "1.0.0", Provides: []plugin.ServiceProvision{{Service: builtin.ServiceComputerUse, Version: "1.0.0"}}},
		Source:   plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, s *plugin.Scope) error {
			s.Provide(builtin.ServiceComputerUse, "1.0.0", m)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	h := &hotFixture{App: a, mgr: mgr, driver: d, api: a.hostAPISvc().Handlers(mgr, hostContractPlugin), input: make(chan struct{}, 32)}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			h.serve(c)
		}
	}()
	return h
}
func (h *hotFixture) serve(c net.Conn) {
	defer c.Close()
	fmt.Fprintln(c, `{"QMP":{}}`)
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		var req struct {
			Execute   string
			Arguments struct{ Filename string }
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			return
		}
		h.requests.Add(1)
		switch req.Execute {
		case "query-mice":
			h.probes.Add(1)
			fmt.Fprintln(c, `{"return":[{"absolute":true,"current":true}]}`)
			continue
		case "input-send-event":
			h.lastInput.Store(sc.Text())
			h.commands.Add(1)
			select {
			case h.input <- struct{}{}:
			default:
			}
		case "screendump":
			pixels := make([]byte, 80*40*3)
			pixels[0] = byte(h.commands.Load())
			if os.WriteFile(req.Arguments.Filename, append([]byte("P6\n80 40\n255\n"), pixels...), 0600) != nil {
				return
			}
		}
		fmt.Fprintln(c, `{"return":{}}`)
	}
}
func TestVMUseHotConsole(t *testing.T) {
	h := newHotFixture(t, "vm:read", "qmp:write", "vm:screen")
	for _, name := range []string{"demo", h.driver.vm.Ref().Key(), "DEMO"} {
		raw, _ := json.Marshal(pluginproto.VMParams{VM: name})
		if _, err := h.api["host/vm.get"](t.Context(), raw); err != nil {
			t.Fatal(err)
		}
	}
	raw := json.RawMessage(`{"version":1,"vm":"demo","steps":[{"action":"mouse_down","x":1},{"action":"capture","format":"png","region":{"width":12,"height":10}},{"action":"mouse_move","x":10},{"action":"capture","format":"png","region":{"width":12,"height":10}},{"action":"mouse_up","x":10},{"action":"capture","format":"png","region":{"width":12,"height":10}}]}`)
	result, err := h.api["host/console.batch"](t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	out := result.(pluginproto.ConsoleBatchResult)
	if out.Error != "" || out.Executed != 6 || len(out.Frames) != 3 || h.probes.Load() != 1 || h.commands.Load() != 3 || h.driver.shows.Load() != 1 {
		t.Fatalf("batch %d %s commands=%d probes=%d show=%d", out.Executed, out.Error, h.commands.Load(), h.probes.Load(), h.driver.shows.Load())
	}
	if out.Frames[0].FrameID == out.Frames[1].FrameID || out.Frames[1].FrameID == out.Frames[2].FrameID {
		t.Fatal("stale capture")
	}
}
func TestVMUseBatchPermissionGate(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	_, err := h.api["host/console.batch"](t.Context(), json.RawMessage(`{"version":1,"vm":"demo","steps":[{"action":"key","key":"a"},{"action":"capture"}]}`))
	if err == nil || !strings.Contains(err.Error(), "vm:screen") || h.commands.Load() != 0 {
		t.Fatal(err)
	}
}
func TestComputerUseTypeSessionCancellation(t *testing.T) {
	for _, mode := range []string{"stop", "pause", "takeover", "plugin"} {
		t.Run(mode, func(t *testing.T) {
			h := newHotFixture(t, "qmp:write")
			done := make(chan error, 1)
			go func() {
				_, err := h.api["host/console.type"](t.Context(), json.RawMessage(`{"vm":"demo","text":"abcdefghijklmnopqrstuvwxyz"}`))
				done <- err
			}()
			select {
			case <-h.input:
			case err := <-done:
				t.Fatal("no input", err)
			case <-time.After(3 * time.Second):
				t.Fatal("typing did not start")
			}
			switch mode {
			case "plugin":
				if _, err := h.api["host/session.update"](t.Context(), json.RawMessage(`{"vm":"demo","paused_for_user":true}`)); err != nil {
					t.Fatal(err)
				}
			case "stop":
				if err := h.StopAgentSession(h.driver.ID(), "demo"); err != nil {
					t.Fatal(err)
				}
			case "pause":
				if err := h.PauseAgentSession(h.driver.ID(), "demo"); err != nil {
					t.Fatal(err)
				}
			case "takeover":
				h.handlePhysicalUserTakeover(h.driver.vm.Ref().Key(), "mouse")
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("typing continued")
			}
		})
	}
}

func TestVMUseBatchTakeoverDuringWait(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	result := make(chan any, 1)
	go func() {
		out, err := h.api["host/console.batch"](t.Context(), json.RawMessage(`{"version":1,"vm":"demo","steps":[{"action":"mouse_down","x":2},{"action":"wait","duration_ms":1500},{"action":"mouse_move","x":60},{"action":"mouse_up","x":60}]}`))
		if err != nil {
			result <- err
			return
		}
		result <- out
	}()
	select {
	case <-h.input:
	case out := <-result:
		t.Fatal(out)
	case <-time.After(3 * time.Second):
		t.Fatal("no press")
	}
	h.handlePhysicalUserTakeover(h.driver.vm.Ref().Key(), "mouse")
	select {
	case value := <-result:
		out, ok := value.(pluginproto.ConsoleBatchResult)
		if !ok || out.Executed > 1 || out.Error == "" || out.ReleaseState != "released" || h.commands.Load() != 2 {
			t.Fatalf("result=%+v, inputs=%d", value, h.commands.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("takeover did not interrupt wait")
	}
}

func TestVMUseBatchRevokesAccessAfterPress(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	result := make(chan any, 1)
	go func() {
		out, err := h.api["host/console.batch"](t.Context(), json.RawMessage(`{"version":1,"vm":"demo","steps":[{"action":"mouse_down"},{"action":"wait","duration_ms":120},{"action":"mouse_move","x":30},{"action":"mouse_up","x":30}]}`))
		if err != nil {
			result <- err
			return
		}
		result <- out
	}()
	select {
	case <-h.input:
	case out := <-result:
		t.Fatal(out)
	case <-time.After(3 * time.Second):
		t.Fatal("no press")
	}
	h.revokeEphemeralVMAccessGuarded(hostContractPlugin, h.driver.vm.Ref().Key(), 0, nil)
	select {
	case value := <-result:
		out, ok := value.(pluginproto.ConsoleBatchResult)
		if !ok || out.Executed > 1 || out.Error == "" || out.ReleaseState != "released" || h.commands.Load() != 2 {
			t.Fatalf("result=%+v, inputs=%d", value, h.commands.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("permission withdrawal did not interrupt gesture")
	}
}

func TestVMUseReleaseRejectsReplacedInventory(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	_, route, err := h.resolveComputerUseVM(t.Context(), h.mgr, hostContractPlugin, "demo", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := route.guard.Identity(); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	row := driver.VMListItem{Name: "demo", DriverID: h.driver.ID(), Dir: h.driver.vm.Directory, State: "running", PID: new(os.Getpid() + 1)}
	h.vm.observed.Order = h.vm.scanner.Next()
	h.vm.live = map[string]driver.VMListItem{h.driver.vm.Ref().Key(): row}
	h.mu.Unlock()
	if err := route.guard.Identity(); err == nil || errors.Is(err, vmuse.ErrEnded) {
		t.Fatalf("replacement while original still alive: %v", err)
	}
}

func TestVMUseBareNameFreshCollision(t *testing.T) {
	h := newHotFixture(t, "vm:read")
	get := func() error {
		_, err := h.api["host/vm.get"](t.Context(), json.RawMessage(`{"vm":"demo"}`))
		return err
	}
	if err := get(); err != nil {
		t.Fatal(err)
	}
	_ = readSnapshot(h.App, t.Context())
	other := &appSecondDriver{id: "other", vms: []driver.VMInfo{{Name: "DEMO", DriverID: "other"}}}
	if err := h.driver.reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.other", Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			h.driver.reg.RegisterGuestDriver(sc, other.ID(), other)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.driver.reg.Reconcile(t.Context())
	var amb *driver.AmbiguousVMError
	if err := get(); !errors.As(err, &amb) {
		t.Fatal("stale alias", err)
	}
}

func TestVMUseMissingShowPIDRequiresFreshOwner(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	h.driver.omitPID = true
	h.driver.onShow = func(context.Context) { h.driver.listPID.Store(int64(os.Getpid() + 1)) }
	_, r, err := h.resolveComputerUseVM(t.Context(), h.mgr, hostContractPlugin, h.driver.vm.Ref().Key(), true)
	if err == nil || r.binding.Token != "" {
		t.Fatal("stale PID bound", err)
	}
	h.driver.listPID.Store(0)
	h.driver.onShow = nil
	if _, r, err = h.resolveComputerUseVM(t.Context(), h.mgr, hostContractPlugin, h.driver.vm.Ref().Key(), true); err != nil || r.binding.Token == "" || h.driver.shows.Load() != 2 {
		t.Fatal("failed query polluted cache", err)
	}
}
func TestVMUseStaleDenialCannotEndSession(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	g := h.capturePluginGenGuard(h.mgr)
	h.mu.Lock()
	h.shell.dataRootGen++
	h.mu.Unlock()
	key := h.driver.vm.Ref().Key()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.sessions.active = map[string]*agentSession{key: {vmKey: key, pluginID: hostContractPlugin, ctx: ctx, cancel: cancel}}
	_, err := h.api["host/console.key"](t.Context(), json.RawMessage(`{"vm":"demo","key":"a"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	h.abortAgentSessionsForPluginPermissionDenial(t.Context(), h.mgr, hostContractPlugin, key, "permission_denied", true, g)
	if ctx.Err() != nil || !h.hasActiveAgentSessionOwnedBy(key, hostContractPlugin) {
		t.Fatal("previous root revoked current session")
	}
}
func TestVMUseWritePinnedAcrossHandoff(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	key := h.driver.vm.Ref().Key()
	_, r, err := h.resolveComputerUseVM(t.Context(), h.mgr, hostContractPlugin, key, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := consoleContext(h.App, t.Context(), r)
	defer stop()
	h.sessions.mu.Lock()
	h.sessions.active[key] = &agentSession{pluginID: hostContractPlugin, controlGen: r.generation, ctx: t.Context()}
	h.sessions.mu.Unlock()
	if !errors.Is(r.guard.Verify(ctx), context.Canceled) {
		t.Fatal("old session followed replacement")
	}
	next, done := consoleContext(h.App, t.Context(), r)
	defer done()
	if next.Err() == nil {
		t.Fatal("registered on replacement")
	}
	h.sessions.mu.Lock()
	h.sessions.active[key] = r.session
	r.session.pluginID = "other"
	h.sessions.mu.Unlock()
	if r.guard.Verify(ctx) == nil {
		t.Fatal("owner not checked")
	}
}
func TestVMUsePluginPauseInterruptsBatchAndAudits(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)
	result := make(chan any, 1)
	go func() {
		v, err := h.api["host/console.batch"](t.Context(), json.RawMessage(`{"vm":"demo","version":1,"steps":[{"action":"mouse_down"},{"action":"wait","duration_ms":1500},{"action":"mouse_up"}]}`))
		if err != nil {
			result <- err
			return
		}
		result <- v
	}()
	select {
	case <-h.input:
	case v := <-result:
		t.Fatal(v)
	case <-time.After(3 * time.Second):
		t.Fatal("missing press")
	}
	if _, err := h.api["host/session.update"](t.Context(), json.RawMessage(`{"vm":"demo","status":"paused_for_user"}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-result:
		out, ok := v.(pluginproto.ConsoleBatchResult)
		if !ok || out.Error != "canceled" || out.ReleaseState != "released" || h.commands.Load() != 2 {
			t.Fatal(v)
		}
	case <-time.After(time.Second):
		t.Fatal("plugin pause did not cancel")
	}
	found := false
	for _, r := range vmuse.Default.Recent(4) {
		if r.Method == "host/console.batch" {
			found = !r.OK && r.ErrorCode == "canceled"
			break
		}
	}
	b, err := os.ReadFile(h.mgr.Layout().LogPath(hostContractPlugin))
	if !found || err != nil || !strings.Contains(string(b), "[HOST_API_ERROR] host/console.batch canceled") || strings.Contains(string(b), "[HOST_API] host/console.batch") {
		t.Fatal(found, err, string(b))
	}
}
func TestVMUseBatchDeadlineIncludesResolution(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	start := time.Now()
	h.driver.onShow = func(c context.Context) {
		d, ok := c.Deadline()
		if !ok || d.Sub(start) > 2*time.Second {
			t.Fatal("no resolution deadline")
		}
		<-c.Done()
	}
	_, err := h.api["host/console.batch"](t.Context(), json.RawMessage(`{"vm":"demo","version":1,"steps":[{"action":"mouse_move"}]}`))
	if !errors.Is(err, context.DeadlineExceeded) || h.commands.Load() != 0 || time.Since(start) > 2200*time.Millisecond {
		t.Fatal(err, time.Since(start))
	}
}
func TestVMUseSSHPartialRead(t *testing.T) {
	if got := readSSHUser("authorized", func(string) ([]byte, error) { return []byte("partial"), errors.New("read") }); got != "" {
		t.Fatal(got)
	}
}

const singleMoveBatch = `{"version":1,"vm":"demo","steps":[{"action":"mouse_move"}]}`

func TestVMUseBatchRateDenialPreservesOwner(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	key := h.driver.vm.Ref().Key()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	original := &agentSession{vmKey: key, vmName: "demo", pluginID: "original", ctx: ctx, cancel: cancel, status: "running", controlGen: h.controlGen}
	h.sessions.active = map[string]*agentSession{key: original}
	for i := 0; i < 130; i++ {
		if h.mgr.Broker().AllowRate(hostContractPlugin) != nil {
			break
		}
	}
	_, err := h.api["host/console.batch"](t.Context(), json.RawMessage(singleMoveBatch))
	if err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatal(err)
	}
	h.sessions.mu.Lock()
	defer h.sessions.mu.Unlock()
	if h.sessions.active[key] != original || ctx.Err() != nil || h.requests.Load() != 0 {
		t.Fatal("denied batch disturbed existing session", ctx.Err(), h.requests.Load())
	}
}

func TestVMUseBatchDeadlineIncludesFirstSessionProbe(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	h.ctx = t.Context()
	entered := make(chan struct{}, 2)
	h.driver.onShow = func(context.Context) { time.Sleep(300 * time.Millisecond) }
	h.driver.onList = func(ctx context.Context) error {
		if !h.hasActiveAgentSessionOwnedBy(h.driver.vm.Ref().Key(), hostContractPlugin) {
			return nil
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			return errors.New("unbounded PID probe")
		}
	}
	start := time.Now()
	_, err := h.api["host/console.batch"](t.Context(), json.RawMessage(singleMoveBatch))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2150*time.Millisecond || len(entered) == 0 || h.requests.Load() != 0 {
		t.Fatal(err, time.Since(start), len(entered), h.requests.Load())
	}
}

func TestVMUseHeldConfigRefreshAndDisconnect(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	for _, key := range []string{"shift", "ctrl"} {
		if key == "ctrl" {
			if err := os.WriteFile(filepath.Join(h.driver.vm.Directory, "vm.toml"), []byte("name='demo'\n# updated"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.api["host/console.key"](t.Context(), json.RawMessage(`{"vm":"demo","key":"`+key+`","down":true}`)); err != nil {
			t.Fatal(err)
		}
	}
	h.releaseHeldForPlugin(hostContractPlugin)
	release, _ := h.lastInput.Load().(string)
	if len(h.heldVMs(hostContractPlugin)) != 0 || !strings.Contains(release, "shift") || !strings.Contains(release, "ctrl") || strings.Count(release, `"down":false`) != 2 || strings.Contains(release, `"down":true`) {
		t.Fatal(release)
	}
}

func TestVMUsePluginStatusPauseResume(t *testing.T) {
	for _, mode := range []string{"plugin", "host", "physical", "explicit"} {
		t.Run(mode, func(t *testing.T) {
			h := newHotFixture(t, "qmp:write")
			write := func() error {
				_, err := h.api["host/console.key"](t.Context(), json.RawMessage(`{"vm":"demo","key":"a"}`))
				return err
			}
			update := func(fields string) {
				t.Helper()
				if _, err := h.api["host/session.update"](t.Context(), json.RawMessage(`{"vm":"demo",`+fields+`}`)); err != nil {
					t.Fatal(err)
				}
			}
			if err := write(); err != nil {
				t.Fatal(err)
			}
			update(`"status":"paused_for_user"`)
			if write() == nil {
				t.Fatal("plugin pause ignored")
			}
			switch mode {
			case "host":
				if err := h.PauseAgentSession(h.driver.ID(), "demo"); err != nil {
					t.Fatal(err)
				}
			case "physical":
				h.handlePhysicalUserTakeover(h.driver.vm.Ref().Key(), "mouse")
			}
			fields := `"status":"running"`
			if mode == "explicit" {
				fields += `,"paused_for_user":true`
			}
			update(fields)
			if err := write(); (err == nil) != (mode == "plugin") {
				t.Fatal("incorrect resume", err)
			}
		})
	}
}
