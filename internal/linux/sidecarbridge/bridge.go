// Package sidecarbridge adapts any Go driver.Driver (and its optional
// CreatePlanProvider / LogDriver interfaces) onto the Reims-Go L3 Sidecar
// JSON-RPC 2.0 protocol (pkg/pluginsdk.Server).
package sidecarbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

const maxCapturedLogBytes = 64 * 1024

// boundedLogBuffer is a concurrency-safe, size-bounded log collector that can
// be frozen before reading so background stderr drainers never race with RPC
// response serialization or retain unbounded memory (H8).
type boundedLogBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	frozen bool
}

func (b *boundedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.frozen {
		return len(p), nil
	}
	remain := maxCapturedLogBytes - b.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			_, _ = b.buf.Write(p[:remain])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedLogBuffer) FreezeAndLines() []string {
	b.mu.Lock()
	b.frozen = true
	s := b.buf.String()
	b.mu.Unlock()
	return splitLogLines(s)
}

// ResolveDataRoot determines the Reims-Go application DataRoot for a sidecar
// driver without mistaking the plugin-private data directory for the app root (H2).
func ResolveDataRoot(explicitFlag string, info pluginsdk.InitInfo) string {
	if v := strings.TrimSpace(explicitFlag); v != "" {
		return filepath.Clean(v)
	}
	if v := strings.TrimSpace(os.Getenv("REIMS_DATA_ROOT")); v != "" {
		return filepath.Clean(v)
	}
	if v := strings.TrimSpace(info.AppDataRoot); v != "" {
		return filepath.Clean(v)
	}
	if d := strings.TrimSpace(info.DataDir); d != "" {
		cleaned := filepath.Clean(d)
		// Backward-compatible fallback for older hosts that only pass <root>/plugins/data/<pluginId>.
		parent := filepath.Dir(cleaned)
		grand := filepath.Dir(parent)
		if strings.EqualFold(filepath.Base(parent), "data") && strings.EqualFold(filepath.Base(grand), "plugins") {
			return filepath.Dir(grand)
		}
		return cleaned
	}
	return ""
}

// activeSessionReporter is optionally implemented by drivers that supervise
// long-lived guest child processes and must prevent idle sidecar shutdown.
type activeSessionReporter interface {
	HasActiveSessions() bool
}

// Register wires all standard `driver/*` JSON-RPC 2.0 handlers for d onto srv.
// The bridge is driver-agnostic and forwards only interfaces and capabilities
// that d explicitly implements and advertises (D3).
func Register(srv *pluginsdk.Server, d driver.Driver) {
	if srv == nil || d == nil {
		return
	}
	srv.SetCapability("driver", map[string]any{
		"id":           d.ID(),
		"capabilities": d.Capabilities(),
	})

	srv.Handle("driver/hasActiveSessions", func(ctx context.Context, _ json.RawMessage) (any, error) {
		if rep, ok := d.(activeSessionReporter); ok {
			return map[string]any{"active": rep.HasActiveSessions()}, nil
		}
		vms, err := d.List(ctx)
		if err != nil {
			return map[string]any{"active": false}, nil
		}
		for _, vm := range vms {
			if strings.EqualFold(strings.TrimSpace(vm.State), "running") {
				return map[string]any{"active": true}, nil
			}
		}
		return map[string]any{"active": false}, nil
	})

	srv.Handle("driver/list", func(ctx context.Context, _ json.RawMessage) (any, error) {
		vms, err := d.List(ctx)
		if err != nil {
			return nil, err
		}
		if vms == nil {
			vms = []driver.VMInfo{}
		}
		return map[string]any{"vms": vms}, nil
	})

	srv.Handle("driver/show", func(ctx context.Context, raw json.RawMessage) (any, error) {
		name, err := decodeVMName(raw)
		if err != nil {
			return nil, err
		}
		return d.Show(ctx, name)
	})

	srv.Handle("driver/validateCreate", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req driver.CreateRequest
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		issues := d.ValidateCreate(ctx, req)
		if issues == nil {
			issues = []driver.ValidationIssue{}
		}
		return map[string]any{"issues": issues}, nil
	})

	srv.Handle("driver/create", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req driver.CreateRequest
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		var out boundedLogBuffer
		if err := d.Create(ctx, req, &out, &out); err != nil {
			return nil, err
		}
		dir := strings.TrimSpace(req.Dir)
		if info, err := d.Show(ctx, req.Name); err == nil && strings.TrimSpace(info.Directory) != "" {
			dir = info.Directory
		}
		return map[string]any{
			"directory": dir,
			"logs":      out.FreezeAndLines(),
		}, nil
	})

	srv.Handle("driver/validateSet", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req driver.SetRequest
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
		}
		issues := d.ValidateSet(ctx, req)
		if issues == nil {
			issues = []driver.ValidationIssue{}
		}
		return map[string]any{"issues": issues}, nil
	})

	srv.Handle("driver/set", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req driver.SetRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		var out boundedLogBuffer
		if err := d.Set(ctx, req, &out, &out); err != nil {
			return nil, err
		}
		return map[string]any{"logs": out.FreezeAndLines()}, nil
	})

	srv.Handle("driver/start", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name    string               `json:"name"`
			Ref     *driver.VMRef        `json:"ref"`
			Intents []plugin.StartIntent `json:"intents"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		ref := driver.VMRef{DriverID: d.ID(), Name: strings.TrimSpace(payload.Name)}
		if payload.Ref != nil {
			if strings.TrimSpace(payload.Ref.Name) != "" {
				ref.Name = strings.TrimSpace(payload.Ref.Name)
			}
			if reqDrv := strings.TrimSpace(payload.Ref.DriverID); reqDrv != "" && !strings.EqualFold(reqDrv, d.ID()) {
				return nil, fmt.Errorf("driver/start ref.driverId %q does not match driver %q", reqDrv, d.ID())
			}
		}
		if ref.Name == "" {
			return nil, errors.New("driver/start requires VM name")
		}
		var out boundedLogBuffer
		res, err := d.Start(ctx, driver.StartRequest{
			Ref:     ref,
			Intents: payload.Intents,
			Stdout:  &out,
			Stderr:  &out,
		})
		if err != nil {
			out.FreezeAndLines()
			return nil, err
		}
		logs := out.FreezeAndLines()
		reportStateBestEffort(ctx, srv, d, ref)
		return map[string]any{
			"logs":       logs,
			"post_start": res.PostStart,
		}, nil
	})

	srv.Handle("driver/stop", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name  string        `json:"name"`
			Ref   *driver.VMRef `json:"ref"`
			Force bool          `json:"force"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" && payload.Ref != nil {
			name = strings.TrimSpace(payload.Ref.Name)
		}
		if name == "" {
			return nil, errors.New("driver/stop requires VM name")
		}
		var out boundedLogBuffer
		if err := d.Stop(ctx, name, payload.Force, &out, &out); err != nil {
			return nil, err
		}
		reportStateBestEffort(ctx, srv, d, driver.VMRef{DriverID: d.ID(), Name: name})
		return map[string]any{"logs": out.FreezeAndLines()}, nil
	})

	srv.Handle("driver/delete", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name      string        `json:"name"`
			Ref       *driver.VMRef `json:"ref"`
			KeepFiles bool          `json:"keep_files"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" && payload.Ref != nil {
			name = strings.TrimSpace(payload.Ref.Name)
		}
		if name == "" {
			return nil, errors.New("driver/delete requires VM name")
		}
		var out boundedLogBuffer
		if err := d.Delete(ctx, name, payload.KeepFiles, &out, &out); err != nil {
			return nil, err
		}
		return map[string]any{"logs": out.FreezeAndLines()}, nil
	})

	srv.Handle("driver/phase", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"phase": driver.PhaseNormal}, nil
	})

	if ld, ok := d.(driver.LogDriver); ok {
		srv.Handle("driver/logs", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var payload struct {
				Name   string        `json:"name"`
				Ref    *driver.VMRef `json:"ref"`
				Serial bool          `json:"serial"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			name := strings.TrimSpace(payload.Name)
			if name == "" && payload.Ref != nil {
				name = strings.TrimSpace(payload.Ref.Name)
			}
			if name == "" {
				return nil, errors.New("driver/logs requires VM name")
			}
			content, err := ld.ReadLogs(ctx, name, payload.Serial)
			if err != nil {
				return nil, err
			}
			return map[string]any{"content": content}, nil
		})
	}

	if cp, ok := driver.CreatePlanProviderOf(d); ok {
		srv.Handle("driver/createPlan", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var in driver.CreatePlanInput
			if len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, err
				}
			}
			return cp.CreatePlan(ctx, in)
		})
	}

	registerStorageHandlers(srv, d)
	registerConsoleHandlers(srv, d)
}

func registerStorageHandlers(srv *pluginsdk.Server, d driver.Driver) {
	if sd, ok := driver.SnapshotDriverOf(d); ok {
		srv.Handle("driver/snapshot.list", func(ctx context.Context, raw json.RawMessage) (any, error) {
			name, err := decodeVMName(raw)
			if err != nil {
				return nil, err
			}
			snaps, err := sd.ListSnapshots(ctx, name)
			if err != nil {
				return nil, err
			}
			if snaps == nil {
				snaps = []driver.DiskSnapshot{}
			}
			return map[string]any{"snapshots": snaps}, nil
		})
		for _, op := range []string{"create", "restore", "delete"} {
			operation := op
			srv.Handle("driver/snapshot."+operation, func(ctx context.Context, raw json.RawMessage) (any, error) {
				var payload struct {
					Name     string        `json:"name"`
					Ref      *driver.VMRef `json:"ref"`
					Snapshot string        `json:"snapshot"`
				}
				if err := json.Unmarshal(raw, &payload); err != nil {
					return nil, err
				}
				name := strings.TrimSpace(payload.Name)
				if name == "" && payload.Ref != nil {
					name = strings.TrimSpace(payload.Ref.Name)
				}
				if name == "" {
					return nil, errors.New("driver/snapshot requires VM name")
				}
				var out bytes.Buffer
				if err := sd.RunSnapshot(ctx, name, operation, payload.Snapshot, &out, &out); err != nil {
					return nil, err
				}
				return map[string]any{"logs": splitLogLines(out.String())}, nil
			})
		}
	}

	if cd, ok := driver.CloneResultDriverOf(d); ok {
		srv.Handle("driver/clone", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var payload struct {
				Name      string        `json:"name"`
				Ref       *driver.VMRef `json:"ref"`
				CloneName string        `json:"clone_name"`
				CloneRef  *driver.VMRef `json:"clone_ref"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			srcName := strings.TrimSpace(payload.Name)
			if srcName == "" && payload.Ref != nil {
				srcName = strings.TrimSpace(payload.Ref.Name)
			}
			cloneName := strings.TrimSpace(payload.CloneName)
			if cloneName == "" && payload.CloneRef != nil {
				cloneName = strings.TrimSpace(payload.CloneRef.Name)
			}
			if srcName == "" || cloneName == "" {
				return nil, errors.New("driver/clone requires source and clone VM names")
			}
			var out bytes.Buffer
			info, err := cd.CloneCoWWithInfo(ctx, srcName, cloneName, &out, &out)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"directory": info.Directory,
				"logs":      splitLogLines(out.String()),
				"vm":        &info,
			}, nil
		})
	} else if cd, ok := driver.CloneDriverOf(d); ok {
		srv.Handle("driver/clone", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var payload struct {
				Name      string        `json:"name"`
				Ref       *driver.VMRef `json:"ref"`
				CloneName string        `json:"clone_name"`
				CloneRef  *driver.VMRef `json:"clone_ref"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			srcName := strings.TrimSpace(payload.Name)
			if srcName == "" && payload.Ref != nil {
				srcName = strings.TrimSpace(payload.Ref.Name)
			}
			cloneName := strings.TrimSpace(payload.CloneName)
			if cloneName == "" && payload.CloneRef != nil {
				cloneName = strings.TrimSpace(payload.CloneRef.Name)
			}
			if srcName == "" || cloneName == "" {
				return nil, errors.New("driver/clone requires source and clone VM names")
			}
			var out bytes.Buffer
			if err := cd.CloneCoW(ctx, srcName, cloneName, &out, &out); err != nil {
				return nil, err
			}
			dir := ""
			if info, err := d.Show(ctx, cloneName); err == nil {
				dir = info.Directory
			}
			return map[string]any{
				"directory": dir,
				"logs":      splitLogLines(out.String()),
			}, nil
		})
	}
}

func registerConsoleHandlers(srv *pluginsdk.Server, d driver.Driver) {
	cd, ok := driver.DriverServesConsole(d)
	if !ok {
		return
	}
	srv.Handle("driver/console.screenshot", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name    string                `json:"name"`
			Ref     *driver.VMRef         `json:"ref"`
			Path    string                `json:"path"`
			MaxEdge int                   `json:"max_edge"`
			Region  *driver.ConsoleRegion `json:"region"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" && payload.Ref != nil {
			name = strings.TrimSpace(payload.Ref.Name)
		}
		if name == "" {
			return nil, errors.New("driver/console.screenshot requires VM name")
		}
		return cd.ConsoleScreenshot(ctx, name, driver.ConsoleScreenshotRequest{
			Path:    payload.Path,
			MaxEdge: payload.MaxEdge,
			Region:  payload.Region,
		})
	})

	srv.Handle("driver/console.pointer", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name       string        `json:"name"`
			Ref        *driver.VMRef `json:"ref"`
			Action     string        `json:"action"`
			X          int           `json:"x"`
			Y          int           `json:"y"`
			Width      int           `json:"width"`
			Height     int           `json:"height"`
			Button     string        `json:"button"`
			Down       *bool         `json:"down"`
			Delta      int           `json:"delta"`
			Horizontal bool          `json:"horizontal"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" && payload.Ref != nil {
			name = strings.TrimSpace(payload.Ref.Name)
		}
		if name == "" {
			return nil, errors.New("driver/console.pointer requires VM name")
		}
		if err := cd.ConsolePointer(ctx, name, driver.ConsolePointerRequest{
			Action:     payload.Action,
			X:          payload.X,
			Y:          payload.Y,
			Width:      payload.Width,
			Height:     payload.Height,
			Button:     payload.Button,
			Down:       payload.Down,
			Delta:      payload.Delta,
			Horizontal: payload.Horizontal,
		}); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	})

	srv.Handle("driver/console.key", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name      string        `json:"name"`
			Ref       *driver.VMRef `json:"ref"`
			Key       string        `json:"key"`
			Modifiers []string      `json:"modifiers"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" && payload.Ref != nil {
			name = strings.TrimSpace(payload.Ref.Name)
		}
		if name == "" {
			return nil, errors.New("driver/console.key requires VM name")
		}
		if err := cd.ConsoleKey(ctx, name, driver.ConsoleKeyRequest{
			Key:       payload.Key,
			Modifiers: payload.Modifiers,
		}); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	})

	srv.Handle("driver/console.type", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var payload struct {
			Name string        `json:"name"`
			Ref  *driver.VMRef `json:"ref"`
			Text string        `json:"text"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(payload.Name)
		if name == "" && payload.Ref != nil {
			name = strings.TrimSpace(payload.Ref.Name)
		}
		if name == "" {
			return nil, errors.New("driver/console.type requires VM name")
		}
		chars, err := cd.ConsoleType(ctx, name, payload.Text)
		if err != nil {
			return nil, err
		}
		return map[string]any{"characters": chars}, nil
	})
}

func decodeVMName(raw json.RawMessage) (string, error) {
	var payload struct {
		Name string        `json:"name"`
		Ref  *driver.VMRef `json:"ref"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	name := strings.TrimSpace(payload.Name)
	if name == "" && payload.Ref != nil {
		name = strings.TrimSpace(payload.Ref.Name)
	}
	if name == "" {
		return "", errors.New("VM name is required")
	}
	return name, nil
}

func splitLogLines(s string) []string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	raw := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

func reportStateBestEffort(ctx context.Context, srv *pluginsdk.Server, d driver.Driver, ref driver.VMRef) {
	if !srv.HasFeature("host.vm.reportState") {
		return
	}
	info, err := d.Show(ctx, ref.Name)
	if err != nil {
		return
	}
	state := info.State
	if state == "" {
		state = "stopped"
	}
	driverID := strings.TrimSpace(ref.DriverID)
	if driverID == "" {
		driverID = strings.TrimSpace(srv.InitInfo().PluginID)
	}
	if driverID == "" {
		driverID = d.ID()
	}
	eps := make([]pluginproto.VMEndpoint, 0, len(info.Endpoints))
	for _, ep := range info.Endpoints {
		eps = append(eps, pluginproto.VMEndpoint{
			Kind:   ep.Kind,
			Host:   ep.Host,
			Port:   ep.Port,
			User:   ep.User,
			Distro: ep.Distro,
			VM:     ep.VM,
			Serial: ep.Serial,
			Ready:  ep.Ready,
		})
	}
	_ = srv.ReportVMState(ctx, pluginproto.ReportedVMState{
		Ref:       pluginproto.VMRef{DriverID: driverID, Name: info.Name},
		State:     state,
		Phase:     info.Phase,
		Endpoints: eps,
	})
}
