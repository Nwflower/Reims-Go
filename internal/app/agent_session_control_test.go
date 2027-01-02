package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/sidecarproc"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func (h *hotFixture) seedSession(t *testing.T, id string) *agentSession {
	t.Helper()
	vm := h.driver.vm
	if _, _, _, err := h.beginAgentSessionGuarded(h.mgr, id, vm, sessionOptions{}, h.capturePluginGenGuard(h.mgr)); err != nil {
		t.Fatal(err)
	}
	return h.sessions.active[vm.Ref().Key()]
}

func TestVMUseHandoffRechecksHostHold(t *testing.T) {
	for _, code := range []string{"session_paused", "user_takeover"} {
		t.Run(code, func(t *testing.T) {
			h := newHotFixture(t, "qmp:write")
			original := h.seedSession(t, "test.previous")
			admitted, proceed := make(chan struct{}), make(chan struct{})
			done := make(chan error, 1)
			go func() {
				_, _, err := h.resolveAdmittedConsole(t.Context(), h.mgr, hostContractPlugin, "demo", true, func(consoleRoute) error {
					close(admitted)
					select {
					case <-proceed:
						return nil
					case <-t.Context().Done():
						return context.Canceled
					}
				})
				done <- err
			}()
			select {
			case <-admitted:
			case err := <-done:
				t.Fatal("failed before admission", err)
			case <-time.After(3 * time.Second):
				t.Fatal("no admission")
			}
			if code == "session_paused" {
				if err := h.PauseAgentSession(h.driver.ID(), "demo"); err != nil {
					t.Fatal(err)
				}
			} else {
				h.handlePhysicalUserTakeover(original.vmKey, "mouse")
			}
			close(proceed)
			if err := <-done; err == nil || !strings.Contains(err.Error(), code) {
				t.Fatal(err)
			}
			h.sessions.mu.Lock()
			defer h.sessions.mu.Unlock()
			if h.sessions.active[original.vmKey] != original || original.ctx.Err() != nil || hostHold(original) != code || h.requests.Load() != 0 {
				t.Fatal("protected owner was replaced")
			}
		})
	}
}

func TestVMUseDeniedPhaseUsesExistingTargets(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	original := h.seedSession(t, hostContractPlugin)
	monitor := &recordingTargets{}
	h.sessions.takeoverMon = monitor
	h.sessions.active["other:demo"] = &agentSession{vmKey: "other:demo", pluginID: "test.other", vmName: "demo", lastOverlayPID: 4242, ctx: t.Context()}
	h.ctx = t.Context()
	h.driver.onList = func(context.Context) error {
		t.Error("unexpected inventory from denial without request")
		return context.Canceled
	}
	h.handlePluginPermissionDeniedForVMGuarded(h.mgr, hostContractPlugin, original.vmKey, "demo", "confirmation_denied", h.capturePluginGenGuard(h.mgr), 0)
	if original.ctx.Err() == nil || monitor.writes != 1 || len(monitor.rules) != 1 || monitor.rules[4242].VMKey != "other:demo" {
		t.Fatal(original.ctx.Err(), monitor.rules)
	}
}

func TestVMUseDeniedPhaseKeepsLatestTakeoverPID(t *testing.T) {
	for _, mode := range []string{"preview", "published", "expired_after_publish", "newer_poll", "poll_rows", "newer_binding", "removed", "invalid_generation"} {
		t.Run(mode, func(t *testing.T) {
			h := newHotFixture(t, "qmp:write")
			a := h.seedSession(t, hostContractPlugin)
			mon := &recordingTargets{}
			h.sessions.takeoverMon = mon
			h.ctx = t.Context()
			h.driver.onList = func(context.Context) error { t.Error("denial queried driver"); return context.Canceled }
			row := driver.VMListItem{DriverID: "test.other", Name: "second", State: "running", PID: new(11)}
			key := vmKeyForDriver(row.DriverID, row.Name)
			sample := func() vmsvc.Scan {
				o, err := observeInventory(h.App)
				if err != nil {
					t.Fatal(err)
				}
				return vmsvc.Scan{Observation: o, Started: time.Now(), Rows: []driver.VMListItem{row}}
			}
			old := sample()
			h.publishVMScan(old)
			b := &agentSession{vmKey: key, driverID: row.DriverID, vmName: row.Name, pluginID: "test.b", lastOverlayPID: 11, lastPIDOrder: old.Order, ctx: t.Context()}
			h.sessions.active[key] = b
			row.PID = new(22)
			h.vm.preview = sample()
			want, order := uint32(22), h.vm.preview.Order
			switch mode {
			case "published", "expired_after_publish":
				h.syncTakeoverTargets()
				if mon.rules[22].VMKey != key || b.lastOverlayPID != 22 || b.lastPIDOrder != order {
					t.Fatal("preview not recorded", mon.rules, b.lastOverlayPID, b.lastPIDOrder)
				}
				if mode == "expired_after_publish" {
					h.vm.preview.Started = time.Now().Add(-2 * pollBusy)
				}
			case "newer_poll", "poll_rows":
				row.PID = new(33)
				h.publishVMScan(sample())
				if mode == "poll_rows" {
					h.vm.live = nil
				}
				want, order = 33, h.vm.observed.Order
			case "newer_binding":
				want, order = 44, h.vm.scanner.Next()
				b.lastOverlayPID, b.lastPIDOrder = want, order
			case "removed":
				h.vm.preview.Rows = nil
				want = 0
			case "invalid_generation":
				h.vm.preview.Key.Generation++
				want, order = 11, old.Order
			}
			h.handlePluginPermissionDeniedForVMGuarded(h.mgr, hostContractPlugin, a.vmKey, a.vmName, "confirmation_denied", h.capturePluginGenGuard(h.mgr), 0)
			if a.ctx.Err() == nil || b.lastOverlayPID != want || b.lastPIDOrder != order || want == 0 && len(mon.rules) != 0 || want != 0 && (len(mon.rules) != 1 || mon.rules[want].VMKey != key) {
				t.Fatalf("target=%v binding=%d/%d want=%d/%d", mon.rules, b.lastOverlayPID, b.lastPIDOrder, want, order)
			}
		})
	}
}

func TestVMUseDeniedBatchBoundsTakeoverRefresh(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	original := h.seedSession(t, hostContractPlugin)
	monitor := &recordingTargets{}
	h.sessions.takeoverMon = monitor
	h.revokeEphemeralVMAccessGuarded(hostContractPlugin, original.vmKey, 0, nil)
	// Keep a second target alive so denial must refresh the native monitor.
	h.sessions.active["other:demo"] = &agentSession{vmKey: "other:demo", pluginID: "test.other", driverID: "other", vmName: "demo", ctx: t.Context()}
	h.ctx = t.Context()
	entered := make(chan struct{}, 1)
	stop := make(chan struct{})
	defer close(stop)
	h.driver.onList = func(ctx context.Context) error {
		if original.ctx.Err() == nil {
			return nil
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stop:
			return context.Canceled
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.api["host/console.batch"](t.Context(), json.RawMessage(singleMoveBatch))
		done <- err
	}()
	select {
	case err := <-done:
		// HostAudit surfaces the expired batch deadline after detaching the owner.
		if monitor.writes != 1 {
			t.Fatal("denied target was not removed after timeout")
		}
		if !errors.Is(err, context.DeadlineExceeded) || original.ctx.Err() == nil || h.hasActiveAgentSessionOwnedBy(original.vmKey, hostContractPlugin) || len(entered) != 1 || h.requests.Load() != 0 {
			t.Fatal(err, len(entered), h.requests.Load())
		}
	case <-time.After(2150 * time.Millisecond):
		t.Fatal("denial blocked in inventory")
	}
}

type queuedEndpoint struct {
	stubInProcessAutoInstallEndpoint
	rpc     *sidecarproc.RPCConn
	ctx     context.Context
	entered chan string
	sent    chan error
}

func (q *queuedEndpoint) Notify(method string, params any) {
	q.entered <- method
	q.sent <- q.rpc.Notify(q.ctx, method, params)
}

func (h *hotFixture) saturatedWriter(t *testing.T, previous string) (*queuedEndpoint, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	rpc := sidecarproc.NewRPCConn(a, a)
	t.Cleanup(rpc.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	t.Cleanup(cancel)
	ep := &queuedEndpoint{rpc: rpc, ctx: ctx, entered: make(chan string, 5), sent: make(chan error, 5)}
	if err := h.mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: previous, Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			sc.Registry().RegisterInProcessEndpoint(sc, ep)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	h.mgr.Registry().Reconcile(ctx)
	// One frame blocked in net.Pipe and all 64 writer slots occupied.
	for range 65 {
		if err := rpc.Notify(ctx, "busy", nil); err != nil {
			t.Fatal(err)
		}
	}
	return ep, b
}

func TestVMUseNoticesDoNotCrossSamePluginRestart(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	const id = "test.previous"
	ep, b := h.saturatedWriter(t, id)
	first := h.seedSession(t, id)
	notifySession(h.App, h.mgr, nil, first, "barrier", map[string]any{})
	select {
	case <-ep.entered:
	case <-time.After(time.Second):
		t.Fatal("writer not blocked")
	}
	if err := h.PauseAgentSession(first.driverID, first.vmName); err != nil {
		t.Fatal(err)
	}
	if err := h.ResumeAgentSession(first.driverID, first.vmName); err != nil {
		t.Fatal(err)
	}
	h.handlePhysicalUserTakeover(first.vmKey, "mouse")
	if err := h.StopAgentSession(first.driverID, first.vmName); err != nil {
		t.Fatal(err)
	}
	second := h.seedSession(t, id)
	if second == first || second.controlGen != first.controlGen || second.vmKey != first.vmKey {
		t.Fatal("missing same-generation restart")
	}
	notifySession(h.App, h.mgr, nil, second, "ready", map[string]any{})
	// New events for the current owner must still arrive after the marker.
	if err := h.PauseAgentSession(second.driverID, second.vmName); err != nil {
		t.Fatal(err)
	}
	if err := h.ResumeAgentSession(second.driverID, second.vmName); err != nil {
		t.Fatal(err)
	}
	h.handlePhysicalUserTakeover(second.vmKey, "mouse")
	checkNotices(t, b, "barrier", "ready", "session/paused", "session/resumed", "console/userTakeover")
}

func TestVMUseHandoffDoesNotWaitForSaturatedWriter(t *testing.T) {
	h := newHotFixture(t, "qmp:write")
	const previous = "test.previous"
	ep, b := h.saturatedWriter(t, previous)
	h.seedSession(t, previous)
	done := make(chan error, 1)
	go func() {
		out, err := h.api["host/console.batch"](ep.ctx, json.RawMessage(singleMoveBatch))
		if err == nil && out.(pluginproto.ConsoleBatchResult).Executed != 1 {
			err = errors.New("batch interrupted")
		}
		done <- err
	}()
	select {
	case method := <-ep.entered:
		if method != "session/stopped" {
			t.Fatal(method)
		}
	case <-time.After(time.Second):
		t.Fatal("missing replacement notice")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("batch waited on previous writer")
	}
	select {
	case err := <-ep.sent:
		t.Fatal("writer not saturated", err)
	default:
	}
	// Queue an old-generation notice, rotate, and enqueue two fresh events.
	other := h.driver.vm
	other.Name = "other"
	if _, _, _, err := h.beginAgentSessionGuarded(h.mgr, previous, other, sessionOptions{}, h.capturePluginGenGuard(h.mgr)); err != nil {
		t.Fatal(err)
	}
	owner := h.sessions.active[other.Ref().Key()]
	notifySession(h.App, h.mgr, nil, owner, "stale", map[string]any{})
	h.mu.Lock()
	h.shell.dataRootGen++
	h.mu.Unlock()
	for _, method := range []string{"first", "second"} {
		notifySession(h.App, h.mgr, nil, owner, method, map[string]any{})
	}
	checkNotices(t, b, "session/stopped", "first", "second")
}

func checkNotices(t *testing.T, b net.Conn, expected ...string) {
	t.Helper()
	_ = b.SetDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReader(b)
	for range 65 {
		if _, err := pluginproto.ReadFrame(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range expected {
		frame, err := pluginproto.ReadFrame(r)
		var v struct{ Method string }
		if err != nil || json.Unmarshal(frame, &v) != nil || v.Method != want {
			t.Fatal(want, string(frame), err)
		}
	}
}
