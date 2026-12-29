package sidecarbridge

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func registerNativeDisplayAndShutdownHandlers(srv *pluginsdk.Server, d driver.Driver) {
	if nd, ok := driver.NativeDisplayDriverOf(d); ok {
		srv.Handle("driver/displayState", func(ctx context.Context, raw json.RawMessage) (any, error) {
			name, err := decodeVMName(raw)
			if err != nil {
				return nil, err
			}
			return nd.DisplayState(ctx, name)
		})
		srv.Handle("driver/setFullscreen", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var payload struct {
				Name       string        `json:"name"`
				Ref        *driver.VMRef `json:"ref"`
				Fullscreen bool          `json:"fullscreen"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			name, err := resolveVMName(payload.Name, payload.Ref, "driver/setFullscreen")
			if err != nil {
				return nil, err
			}
			fs, err := nd.SetFullscreen(ctx, name, payload.Fullscreen)
			if err != nil {
				return nil, err
			}
			return map[string]any{"fullscreen": fs}, nil
		})
		srv.Handle("driver/focusDisplay", func(ctx context.Context, raw json.RawMessage) (any, error) {
			name, err := decodeVMName(raw)
			if err != nil {
				return nil, err
			}
			if err := nd.FocusDisplay(ctx, name); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		})
	}

	if gs, ok := driver.GracefulShutdownDriverOf(d); ok {
		srv.Handle("driver/requestGracefulShutdown", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var payload struct {
				Name          string        `json:"name"`
				Ref           *driver.VMRef `json:"ref"`
				WaitTimeoutMs int64         `json:"wait_timeout_ms"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			name, err := resolveVMName(payload.Name, payload.Ref, "driver/requestGracefulShutdown")
			if err != nil {
				return nil, err
			}
			wait := time.Duration(payload.WaitTimeoutMs) * time.Millisecond
			err = gs.RequestGracefulShutdown(ctx, name, wait)
			if errors.Is(err, driver.ErrGracefulShutdownTimeout) {
				return map[string]any{"timed_out": true, "error_code": "timed_out"}, nil
			}
			if err != nil {
				return nil, err
			}
			reportStateBestEffort(ctx, srv, d, driver.VMRef{DriverID: d.ID(), Name: name})
			return map[string]any{"timed_out": false}, nil
		})
		srv.Handle("driver/forceStop", func(ctx context.Context, raw json.RawMessage) (any, error) {
			var payload struct {
				Name               string        `json:"name"`
				Ref                *driver.VMRef `json:"ref"`
				ExpectedSessionGen uint64        `json:"expected_session_gen"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, err
			}
			name, err := resolveVMName(payload.Name, payload.Ref, "driver/forceStop")
			if err != nil {
				return nil, err
			}
			err = gs.ForceStop(ctx, name, payload.ExpectedSessionGen)
			if errors.Is(err, driver.ErrSessionGenerationMismatch) {
				return map[string]any{"ok": false, "error_code": "session_gen_mismatch", "message": err.Error()}, nil
			}
			if err != nil {
				return nil, err
			}
			reportStateBestEffort(ctx, srv, d, driver.VMRef{DriverID: d.ID(), Name: name})
			return map[string]any{"ok": true}, nil
		})
	}
}
