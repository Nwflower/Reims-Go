package vmmdriver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

const (
	tabletAbsMax = 32767
	keyLeftShift = 42
	keyLeftCtrl  = 29
	keyLeftAlt   = 56
	keyLeftMeta  = 125
)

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

var (
	_ driver.ConsoleDriver  = (*Driver)(nil)
	_ driver.DriverMetadata = (*Driver)(nil)
)

// ConsoleEndpoint advertises that vmmdriver serves screenshots and input directly
// via reims-vmm's Control Plane v1 virtio-gpu / virtio-input RPCs.
func (d *Driver) ConsoleEndpoint() string { return driver.ConsoleEndpointDriver }
func (d *Driver) PasteCombo() string      { return "ctrl+v" }
func (d *Driver) Keymap() string          { return "evdev" }

// ConsoleScreenshot writes the current virtio-gpu PNG framebuffer to req.Path.
func (d *Driver) ConsoleScreenshot(ctx context.Context, name string, req driver.ConsoleScreenshotRequest) (driver.ConsoleScreenshotResult, error) {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return driver.ConsoleScreenshotResult{}, fmt.Errorf("reims-vmm VM %q is not running", name)
	}
	return sess.client.ConsoleScreenshot(ctx, req)
}

// ConsoleScreenshot writes the current virtio-gpu PNG framebuffer to req.Path via ControlClient.
func (c *ControlClient) ConsoleScreenshot(ctx context.Context, req driver.ConsoleScreenshotRequest) (driver.ConsoleScreenshotResult, error) {
	if strings.TrimSpace(req.Path) == "" {
		return driver.ConsoleScreenshotResult{}, errors.New("screenshot path is required")
	}
	if _, err := c.DisplayScreenshot(ctx, req.Path); err != nil {
		return driver.ConsoleScreenshotResult{}, err
	}
	info, _ := c.DisplayInfo(ctx)
	res := driver.ConsoleScreenshotResult{
		Path:         req.Path,
		Format:       "png",
		Width:        info.Width,
		Height:       info.Height,
		SourceWidth:  info.Width,
		SourceHeight: info.Height,
	}
	if req.Region != nil || req.MaxEdge > 0 {
		outW, outH, srcW, srcH, err := transformScreenshotPNG(req.Path, req.Region, req.MaxEdge)
		if err != nil {
			return driver.ConsoleScreenshotResult{}, err
		}
		res.Width = outW
		res.Height = outH
		res.SourceWidth = srcW
		res.SourceHeight = srcH
	}
	return res, nil
}

func transformScreenshotPNG(path string, region *driver.ConsoleRegion, maxEdge int) (outW, outH, srcW, srcH int, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("read screenshot: %w", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("decode screenshot png: %w", err)
	}
	bounds := img.Bounds()
	srcW, srcH = bounds.Dx(), bounds.Dy()
	cur := img

	if region != nil {
		if region.Width <= 0 || region.Height <= 0 || region.X < 0 || region.Y < 0 {
			return 0, 0, 0, 0, fmt.Errorf("invalid screenshot region %+v", *region)
		}
		cropRect := image.Rect(
			bounds.Min.X+region.X,
			bounds.Min.Y+region.Y,
			bounds.Min.X+region.X+region.Width,
			bounds.Min.Y+region.Y+region.Height,
		).Intersect(bounds)
		if cropRect.Empty() {
			return 0, 0, 0, 0, fmt.Errorf("screenshot region %+v lies outside %dx%d frame", *region, srcW, srcH)
		}
		dst := image.NewNRGBA(image.Rect(0, 0, cropRect.Dx(), cropRect.Dy()))
		draw.Draw(dst, dst.Bounds(), cur, cropRect.Min, draw.Src)
		cur = dst
	}

	if maxEdge > 0 {
		cb := cur.Bounds()
		w, h := cb.Dx(), cb.Dy()
		if w > maxEdge || h > maxEdge {
			var nw, nh int
			if w >= h {
				nw = maxEdge
				nh = max(1, (h*maxEdge+w/2)/w)
			} else {
				nh = maxEdge
				nw = max(1, (w*maxEdge+h/2)/h)
			}
			cur = scaleImageNearest(cur, nw, nh)
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, cur); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("encode screenshot png: %w", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return 0, 0, 0, 0, fmt.Errorf("write transformed screenshot: %w", err)
	}
	fb := cur.Bounds()
	return fb.Dx(), fb.Dy(), srcW, srcH, nil
}

func scaleImageNearest(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := sb.Min.Y + (y*sh)/dstH
		for x := 0; x < dstW; x++ {
			sx := sb.Min.X + (x*sw)/dstW
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

// ConsolePointer translates a driver.ConsolePointerRequest into virtio-tablet events.
func (d *Driver) ConsolePointer(ctx context.Context, name string, req driver.ConsolePointerRequest) error {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return fmt.Errorf("reims-vmm VM %q is not running", name)
	}
	return sess.client.ConsolePointer(ctx, req)
}

// ConsolePointer translates a driver.ConsolePointerRequest into virtio-tablet events via ControlClient.
func (c *ControlClient) ConsolePointer(ctx context.Context, req driver.ConsolePointerRequest) error {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	hasCoords := action == "" || action == "move" || req.Width > 0 || req.Height > 0 || req.X != 0 || req.Y != 0

	var tx, ty uint32
	if hasCoords {
		w, h := req.Width, req.Height
		if w <= 0 || h <= 0 {
			if info, err := c.DisplayInfo(ctx); err == nil && info.Width > 0 && info.Height > 0 {
				w, h = info.Width, info.Height
			} else {
				w, h = 1280, 720
			}
		}
		tx = scaleCoord(req.X, w)
		ty = scaleCoord(req.Y, h)
		c.mu.Lock()
		c.lastPtrX = tx
		c.lastPtrY = ty
		c.hasLastPtr = true
		c.mu.Unlock()
	} else {
		c.mu.Lock()
		if c.hasLastPtr {
			tx, ty = c.lastPtrX, c.lastPtrY
		}
		c.mu.Unlock()
	}
	btnMask := pointerButtonMask(req.Button)

	switch action {
	case "", "move":
		c.mu.Lock()
		held := c.pointerButtons
		c.mu.Unlock()
		return c.InputPointer(ctx, tx, ty, held, 0)
	case "click":
		if btnMask == 0 {
			btnMask = 1
		}
		c.mu.Lock()
		held := c.pointerButtons
		c.mu.Unlock()
		if err := c.InputPointer(ctx, tx, ty, held|btnMask, 0); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		return c.InputPointer(ctx, tx, ty, held&^btnMask, 0)
	case "button":
		if btnMask == 0 {
			btnMask = 1
		}
		c.mu.Lock()
		if req.Down != nil && !*req.Down {
			c.pointerButtons &^= btnMask
		} else {
			c.pointerButtons |= btnMask
		}
		nextMask := c.pointerButtons
		c.mu.Unlock()
		return c.InputPointer(ctx, tx, ty, nextMask, 0)
	case "scroll":
		if req.Horizontal {
			return errors.New("horizontal scroll is not supported by reims-vmm virtio-tablet")
		}
		c.mu.Lock()
		held := c.pointerButtons
		c.mu.Unlock()
		return c.InputPointer(ctx, tx, ty, held, int32(req.Delta))
	default:
		return fmt.Errorf("unsupported pointer action %q", req.Action)
	}
}

// ConsoleKey injects a key press + release (with optional modifiers) via virtio-keyboard.
func (d *Driver) ConsoleKey(ctx context.Context, name string, req driver.ConsoleKeyRequest) error {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return fmt.Errorf("reims-vmm VM %q is not running", name)
	}
	return sess.client.ConsoleKey(ctx, req)
}

// ConsoleKey injects a key press + release (with optional modifiers) via ControlClient.
func (c *ControlClient) ConsoleKey(ctx context.Context, req driver.ConsoleKeyRequest) error {
	code, shift, ok := mapKeyNameToEvdev(req.Key)
	if !ok {
		return fmt.Errorf("unsupported key %q", req.Key)
	}
	var mods []uint16
	if shift {
		mods = append(mods, keyLeftShift)
	}
	for _, m := range req.Modifiers {
		if mc, ok := mapModifierToEvdev(m); ok {
			mods = append(mods, mc)
		}
	}
	for _, mc := range mods {
		if err := c.InputKey(ctx, mc, true); err != nil {
			return err
		}
	}
	if err := c.InputKey(ctx, code, true); err != nil {
		return err
	}
	if err := c.InputKey(ctx, code, false); err != nil {
		return err
	}
	for i := len(mods) - 1; i >= 0; i-- {
		if err := c.InputKey(ctx, mods[i], false); err != nil {
			return err
		}
	}
	return nil
}

// ConsoleType types UTF-8 ASCII text through virtio-keyboard and returns the character count.
func (d *Driver) ConsoleType(ctx context.Context, name, text string) (int, error) {
	sess := d.getSession(name)
	if sess == nil || sess.client == nil {
		return 0, fmt.Errorf("reims-vmm VM %q is not running", name)
	}
	return sess.client.ConsoleType(ctx, text)
}

// ConsoleType types UTF-8 ASCII text through virtio-keyboard via ControlClient.
func (c *ControlClient) ConsoleType(ctx context.Context, text string) (int, error) {
	typed := 0
	for _, r := range text {
		code, shift, ok := mapRuneToEvdev(r)
		if !ok {
			continue
		}
		if shift {
			if err := c.InputKey(ctx, keyLeftShift, true); err != nil {
				return typed, err
			}
		}
		if err := c.InputKey(ctx, code, true); err != nil {
			return typed, err
		}
		if err := c.InputKey(ctx, code, false); err != nil {
			return typed, err
		}
		if shift {
			if err := c.InputKey(ctx, keyLeftShift, false); err != nil {
				return typed, err
			}
		}
		typed++
	}
	return typed, nil
}

func scaleCoord(pos, span int) uint32 {
	if span <= 1 || pos <= 0 {
		return 0
	}
	if pos >= span {
		return tabletAbsMax
	}
	return uint32(uint64(pos) * tabletAbsMax / uint64(span))
}

func pointerButtonMask(button string) uint8 {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "left", "primary":
		return 1
	case "right", "secondary":
		return 2
	case "middle":
		return 4
	default:
		return 0
	}
}

func mapModifierToEvdev(mod string) (uint16, bool) {
	switch strings.ToLower(strings.TrimSpace(mod)) {
	case "shift", "lshift":
		return keyLeftShift, true
	case "ctrl", "control", "lctrl":
		return keyLeftCtrl, true
	case "alt", "option", "lalt":
		return keyLeftAlt, true
	case "meta", "super", "cmd", "command", "win":
		return keyLeftMeta, true
	default:
		return 0, false
	}
}

var namedEvdevKeys = map[string]uint16{
	"esc": 1, "escape": 1,
	"backspace": 14, "tab": 15,
	"enter": 28, "return": 28,
	"space": 57,
	"f1":    59, "f2": 60, "f3": 61, "f4": 62, "f5": 63, "f6": 64,
	"f7": 65, "f8": 66, "f9": 67, "f10": 68, "f11": 87, "f12": 88,
	"home": 102, "up": 103, "pageup": 104,
	"left": 105, "right": 106, "end": 107, "down": 108, "pagedown": 109,
	"insert": 110, "delete": 111,
}

func mapKeyNameToEvdev(key string) (uint16, bool, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return 0, false, false
	}
	if code, ok := namedEvdevKeys[strings.ToLower(k)]; ok {
		return code, false, true
	}
	runes := []rune(k)
	if len(runes) == 1 {
		return mapRuneToEvdev(runes[0])
	}
	return 0, false, false
}

var runeEvdevTable = map[rune]struct {
	code  uint16
	shift bool
}{
	'1': {2, false}, '!': {2, true}, '2': {3, false}, '@': {3, true},
	'3': {4, false}, '#': {4, true}, '4': {5, false}, '$': {5, true},
	'5': {6, false}, '%': {6, true}, '6': {7, false}, '^': {7, true},
	'7': {8, false}, '&': {8, true}, '8': {9, false}, '*': {9, true},
	'9': {10, false}, '(': {10, true}, '0': {11, false}, ')': {11, true},
	'-': {12, false}, '_': {12, true}, '=': {13, false}, '+': {13, true},
	'\t': {15, false}, '\n': {28, false}, '\r': {28, false}, ' ': {57, false},
	'q': {16, false}, 'w': {17, false}, 'e': {18, false}, 'r': {19, false},
	't': {20, false}, 'y': {21, false}, 'u': {22, false}, 'i': {23, false},
	'o': {24, false}, 'p': {25, false}, '[': {26, false}, '{': {26, true},
	']': {27, false}, '}': {27, true},
	'a': {30, false}, 's': {31, false}, 'd': {32, false}, 'f': {33, false},
	'g': {34, false}, 'h': {35, false}, 'j': {36, false}, 'k': {37, false},
	'l': {38, false}, ';': {39, false}, ':': {39, true}, '\'': {40, false},
	'"': {40, true}, '`': {41, false}, '~': {41, true}, '\\': {43, false},
	'|': {43, true},
	'z': {44, false}, 'x': {45, false}, 'c': {46, false}, 'v': {47, false},
	'b': {48, false}, 'n': {49, false}, 'm': {50, false}, ',': {51, false},
	'<': {51, true}, '.': {52, false}, '>': {52, true}, '/': {53, false},
	'?': {53, true},
}

func mapRuneToEvdev(r rune) (uint16, bool, bool) {
	if r >= 'A' && r <= 'Z' {
		if entry, ok := runeEvdevTable[r-'A'+'a']; ok {
			return entry.code, true, true
		}
	}
	if entry, ok := runeEvdevTable[r]; ok {
		return entry.code, entry.shift, true
	}
	return 0, false, false
}
