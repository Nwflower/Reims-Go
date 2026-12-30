package vmmproto

import "context"

// DisplayInfo is the payload returned by the control plane `display.info` RPC.
type DisplayInfo struct {
	WindowGen     uint64 `json:"window_gen,omitempty"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Active        bool   `json:"active"`
	FrameCount    uint64 `json:"frame_count"`
	WindowCreated bool   `json:"window_created,omitempty"`
	Fullscreen    bool   `json:"fullscreen,omitempty"`
	HWND          uint64 `json:"hwnd,omitempty"`
}

// DisplayInfo queries active virtio-gpu display dimensions and frame count.
func (c *ControlClient) DisplayInfo(ctx context.Context) (DisplayInfo, error) {
	var res DisplayInfo
	err := c.Call(ctx, "display.info", nil, &res)
	return res, err
}

// DisplayScreenshot asks reims-vmm to write the current virtio-gpu PNG framebuffer to path.
func (c *ControlClient) DisplayScreenshot(ctx context.Context, path string) (int, error) {
	var res struct {
		OK    bool   `json:"ok"`
		Path  string `json:"path"`
		Bytes int    `json:"bytes"`
	}
	if err := c.Call(ctx, "display.screenshot", map[string]any{"path": path}, &res); err != nil {
		return 0, err
	}
	return res.Bytes, nil
}

// InputKey injects a single Linux evdev keycode press or release via virtio-keyboard.
func (c *ControlClient) InputKey(ctx context.Context, code uint16, pressed bool) error {
	return c.Call(ctx, "input.key", map[string]any{"code": code, "pressed": pressed}, nil)
}

// InputPointer injects absolute pointer coordinates (0..32767), button mask, and optional wheel scroll.
func (c *ControlClient) InputPointer(ctx context.Context, x, y uint32, buttons uint8, scroll int32) error {
	params := map[string]any{"x": x, "y": y, "buttons": buttons}
	if scroll != 0 {
		params["scroll"] = scroll
	}
	return c.Call(ctx, "input.pointer", params, nil)
}
