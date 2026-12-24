package hostclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// ScreenshotMeta carries frame geometry and blank-screen metadata returned by the host.
type ScreenshotMeta struct {
	Width        int
	Height       int
	SourceWidth  int
	SourceHeight int
	Blank        bool
}

// HostAPI abstracts all reverse Host RPCs required by the auto-install runner.
type HostAPI interface {
	BeginSession(ctx context.Context, req pluginsdk.SessionBeginRequest) error
	UpdateSession(ctx context.Context, req pluginsdk.SessionUpdateRequest) error
	EndSession(ctx context.Context, vm string) error
	Confirm(ctx context.Context, req pluginsdk.ConfirmRequest) (pluginsdk.ConfirmResult, error)
	Notify(ctx context.Context, title, body string) error
	Screenshot(ctx context.Context, req pluginsdk.ScreenshotRequest) (image.Image, ScreenshotMeta, error)
	PointerMove(ctx context.Context, vm string, x, y, width, height int) error
	PointerClick(ctx context.Context, vm, button string) error
	KeyPress(ctx context.Context, vm, key string, modifiers ...string) error
	TypeText(ctx context.Context, vm, text string) (int, error)
	TypeSecret(ctx context.Context, vm, setting string) (int, error)
	FinishInstall(ctx context.Context, vm string) (map[string]any, error)
	RestartVM(ctx context.Context, vm string) (map[string]any, error)
	Telemetry(ctx context.Context, vm string) (pluginsdk.VMTelemetry, error)
}

// CallHostFunc invokes a host-owned reverse RPC method on behalf of the built-in
// plugin through the plugin manager's broker and permission checks.
type CallHostFunc func(ctx context.Context, method string, params any, out any) error

// InProcessClient implements HostAPI in-process over the host's plugin RPC
// handler pipeline while preserving the exact wire contract and authorization
// boundary used by external Sidecars.
type InProcessClient struct {
	callHost CallHostFunc
}

// NewInProcessClient creates a HostAPI client backed by callHost.
func NewInProcessClient(callHost CallHostFunc) *InProcessClient {
	return &InProcessClient{callHost: callHost}
}

func (c *InProcessClient) call(ctx context.Context, method string, params any, out any) error {
	if c == nil || c.callHost == nil {
		return errors.New("host API callback is unavailable")
	}
	return c.callHost(ctx, method, params, out)
}

func (c *InProcessClient) BeginSession(ctx context.Context, req pluginsdk.SessionBeginRequest) error {
	return c.call(ctx, "host/session.begin", req, nil)
}

func (c *InProcessClient) UpdateSession(ctx context.Context, req pluginsdk.SessionUpdateRequest) error {
	return c.call(ctx, "host/session.update", req, nil)
}

func (c *InProcessClient) EndSession(ctx context.Context, vm string) error {
	return c.call(ctx, "host/session.end", map[string]any{"vm": vm}, nil)
}

func (c *InProcessClient) Confirm(ctx context.Context, req pluginsdk.ConfirmRequest) (pluginsdk.ConfirmResult, error) {
	var resp pluginsdk.ConfirmResult
	err := c.call(ctx, "host/ui.confirm", req, &resp)
	return resp, err
}

func (c *InProcessClient) Notify(ctx context.Context, title, body string) error {
	return c.call(ctx, "host/notify", map[string]any{"title": title, "body": body}, nil)
}

func (c *InProcessClient) Screenshot(ctx context.Context, req pluginsdk.ScreenshotRequest) (image.Image, ScreenshotMeta, error) {
	var res pluginsdk.ScreenshotResult
	if err := c.call(ctx, "host/console.screenshot", req, &res); err != nil {
		return nil, ScreenshotMeta{}, err
	}
	raw, err := base64.StdEncoding.DecodeString(res.Data)
	if err != nil {
		return nil, ScreenshotMeta{}, fmt.Errorf("decode screenshot base64: %w", err)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, ScreenshotMeta{}, fmt.Errorf("decode screenshot image: %w", err)
	}
	return img, ScreenshotMeta{
		Width:        res.Width,
		Height:       res.Height,
		SourceWidth:  res.SourceWidth,
		SourceHeight: res.SourceHeight,
		Blank:        res.Blank,
	}, nil
}

func (c *InProcessClient) PointerMove(ctx context.Context, vm string, x, y, width, height int) error {
	return c.call(ctx, "host/console.pointer", pluginsdk.ConsolePointerRequest{
		VM: vm, Action: "move", X: x, Y: y, Width: width, Height: height,
	}, nil)
}

func (c *InProcessClient) PointerClick(ctx context.Context, vm, button string) error {
	if button == "" {
		button = "left"
	}
	return c.call(ctx, "host/console.pointer", pluginsdk.ConsolePointerRequest{
		VM: vm, Action: "click", Button: button,
	}, nil)
}

func (c *InProcessClient) KeyPress(ctx context.Context, vm, key string, modifiers ...string) error {
	return c.call(ctx, "host/console.key", map[string]any{
		"vm":        vm,
		"key":       key,
		"modifiers": modifiers,
	}, nil)
}

func (c *InProcessClient) TypeText(ctx context.Context, vm, text string) (int, error) {
	var resp struct {
		Characters int `json:"characters"`
	}
	err := c.call(ctx, "host/console.type", map[string]any{"vm": vm, "text": text}, &resp)
	return resp.Characters, err
}

func (c *InProcessClient) TypeSecret(ctx context.Context, vm, setting string) (int, error) {
	var resp struct {
		Characters int `json:"characters"`
	}
	err := c.call(ctx, "host/console.typeSecret", map[string]any{"vm": vm, "setting": setting}, &resp)
	return resp.Characters, err
}

func (c *InProcessClient) FinishInstall(ctx context.Context, vm string) (map[string]any, error) {
	var resp map[string]any
	err := c.call(ctx, "host/vm.finishInstall", map[string]any{"vm": vm}, &resp)
	return resp, err
}

func (c *InProcessClient) RestartVM(ctx context.Context, vm string) (map[string]any, error) {
	var resp map[string]any
	err := c.call(ctx, "host/vm.restart", map[string]any{"vm": vm}, &resp)
	return resp, err
}

func (c *InProcessClient) Telemetry(ctx context.Context, vm string) (pluginsdk.VMTelemetry, error) {
	var resp pluginsdk.VMTelemetry
	err := c.call(ctx, "host/vm.telemetry", map[string]any{"vm": vm}, &resp)
	return resp, err
}
