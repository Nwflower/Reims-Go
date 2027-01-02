package arm64driver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

const (
	tabletAbsMax = 32767
	evdevLShift  = 42
)

func (*Driver) ConsoleEndpoint() string { return driver.ConsoleEndpointDriver }
func (*Driver) PasteCombo() string      { return "meta_l+v" }
func (*Driver) Keymap() string          { return "evdev" }

func (d *Driver) consoleClient(name string) (fyrun.ConsoleClient, error) {
	dir, err := d.vmDir(name)
	if err != nil {
		return fyrun.ConsoleClient{}, err
	}
	st, running := d.manager().InspectRunning(dir)
	if !running || st.Endpoint == "" {
		return fyrun.ConsoleClient{}, fmt.Errorf("FyRun ARM64 VM %q is not running", name)
	}
	return fyrun.ConsoleClient{Endpoint: st.Endpoint}, nil
}

func (d *Driver) ConsoleScreenshot(ctx context.Context, name string, req driver.ConsoleScreenshotRequest) (driver.ConsoleScreenshotResult, error) {
	client, err := d.consoleClient(name)
	if err != nil {
		return driver.ConsoleScreenshotResult{}, err
	}
	return screenshotViaClient(ctx, client, req, d.images)
}

func screenshotViaClient(ctx context.Context, client fyrun.ConsoleClient, req driver.ConsoleScreenshotRequest, images driver.ConsoleFrameImages) (driver.ConsoleScreenshotResult, error) {
	if strings.TrimSpace(req.Path) == "" {
		return driver.ConsoleScreenshotResult{}, errors.New("screenshot path is required")
	}
	if err := client.ScreenshotToPath(ctx, req.Path); err != nil {
		return driver.ConsoleScreenshotResult{}, err
	}
	info, _ := client.DisplayInfo(ctx)
	res := driver.ConsoleScreenshotResult{
		Path:         req.Path,
		Format:       "png",
		Width:        int(info.Width),
		Height:       int(info.Height),
		SourceWidth:  int(info.Width),
		SourceHeight: int(info.Height),
	}
	if req.Region != nil || req.MaxEdge > 0 {
		outW, outH, srcW, srcH, err := transformPNG(req.Path, req.Region, req.MaxEdge, images)
		if err != nil {
			return driver.ConsoleScreenshotResult{}, err
		}
		res.Width, res.Height = outW, outH
		res.SourceWidth, res.SourceHeight = srcW, srcH
	}
	return res, nil
}

func transformPNG(path string, region *driver.ConsoleRegion, maxEdge int, images driver.ConsoleFrameImages) (outW, outH, srcW, srcH int, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return 0, 0, 0, 0, err
	}
	bounds := img.Bounds()
	srcW, srcH = bounds.Dx(), bounds.Dy()
	cur, err := driver.CropConsoleFrame(img, region)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	if maxEdge > 0 {
		if images.Scale != nil {
			cur = images.Scale(cur, maxEdge)
		} else {
			cur = scaleNearest(cur, maxEdge)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, cur); err != nil {
		return 0, 0, 0, 0, err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		return 0, 0, 0, 0, err
	}
	cb := cur.Bounds()
	return cb.Dx(), cb.Dy(), srcW, srcH, nil
}

func scaleNearest(src image.Image, maxEdge int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxEdge && h <= maxEdge {
		return src
	}
	var nw, nh int
	if w >= h {
		nw, nh = maxEdge, max(1, (h*maxEdge+w/2)/w)
	} else {
		nh, nw = maxEdge, max(1, (w*maxEdge+h/2)/h)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := range nh {
		sy := b.Min.Y + y*h/nh
		for x := range nw {
			dst.Set(x, y, src.At(b.Min.X+x*w/nw, sy))
		}
	}
	return dst
}

// pointerState is the tablet state the guest last saw. VM use sends the move and
// the click as separate requests, and only the move carries coordinates.
type pointerState struct {
	pid       int
	createdAt int64
	mu        sync.Mutex
	x, y      uint32
	buttons   uint8
}

func (d *Driver) pointerState(st fyrun.RuntimeState) *pointerState {
	// The pipe is named after the directory and survives guest reboots.
	next := &pointerState{pid: st.PID, createdAt: st.CreatedAt}
	for {
		old, _ := d.pointers.LoadOrStore(st.Endpoint, next)
		prev := old.(*pointerState)
		if prev.pid == st.PID && prev.createdAt == st.CreatedAt {
			return prev
		}
		if d.pointers.CompareAndSwap(st.Endpoint, prev, next) {
			return next
		}
	}
}

func (d *Driver) ConsolePointer(ctx context.Context, name string, req driver.ConsolePointerRequest) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	mgr := d.manager()
	st, running := mgr.InspectRunning(dir)
	if !running || st.Endpoint == "" {
		return fmt.Errorf("FyRun ARM64 VM %q is not running", name)
	}
	client := fyrun.ConsoleClient{Endpoint: st.Endpoint}
	ctx = client.WithDialCheck(ctx, func() error {
		if current, ok := mgr.InspectRunning(dir); !ok || current != st {
			return errors.New("ARM64 VM restarted during pointer input")
		}
		return nil
	})
	return pointerViaClient(ctx, client, d.pointerState(st), req)
}

func pointerViaClient(ctx context.Context, client fyrun.ConsoleClient, state *pointerState, req driver.ConsolePointerRequest) error {
	state.mu.Lock()
	defer state.mu.Unlock()

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "move" || req.Width > 0 || req.Height > 0 || req.X != 0 || req.Y != 0 {
		w, h := req.Width, req.Height
		if w <= 0 || h <= 0 {
			if info, err := client.DisplayInfo(ctx); err == nil && info.Width > 0 && info.Height > 0 {
				w, h = int(info.Width), int(info.Height)
			} else {
				w, h = 1280, 720
			}
		}
		state.x, state.y = scaleTabletCoord(req.X, w), scaleTabletCoord(req.Y, h)
	}
	mask := pointerButtonMask(req.Button)

	switch action {
	case "move":
		return client.SendPointer(ctx, state.x, state.y, state.buttons, 0)
	case "button":
		if mask == 0 {
			return fmt.Errorf("unsupported pointer button %q", req.Button)
		}
		if req.Down == nil || *req.Down {
			state.buttons |= mask
		} else {
			state.buttons &^= mask
		}
		return client.SendPointer(ctx, state.x, state.y, state.buttons, 0)
	case "click":
		if mask == 0 {
			return fmt.Errorf("unsupported pointer button %q", req.Button)
		}
		if err := client.SendPointer(ctx, state.x, state.y, state.buttons|mask, 0); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		state.buttons &^= mask
		return client.SendPointer(ctx, state.x, state.y, state.buttons, 0)
	case "scroll":
		if req.Horizontal {
			return errors.New("horizontal scroll is not supported by the FyRun tablet")
		}
		return driver.SendScrollNotches(ctx, req.Delta, func(notch int32) error {
			return client.SendPointer(ctx, state.x, state.y, state.buttons, notch)
		})
	default:
		return fmt.Errorf("unsupported pointer action %q", req.Action)
	}
}

func scaleTabletCoord(v, extent int) uint32 {
	if extent <= 1 || v <= 0 {
		return 0
	}
	if v >= extent-1 {
		return tabletAbsMax
	}
	return uint32((v*tabletAbsMax + (extent-1)/2) / (extent - 1))
}

func pointerButtonMask(button string) uint8 {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		return 1
	case "right":
		return 2
	case "middle":
		return 4
	default:
		return 0
	}
}

func (d *Driver) ConsoleKey(ctx context.Context, name string, req driver.ConsoleKeyRequest) error {
	client, err := d.consoleClient(name)
	if err != nil {
		return err
	}
	return keyViaClient(ctx, client, req)
}

func keyViaClient(ctx context.Context, client fyrun.ConsoleClient, req driver.ConsoleKeyRequest) error {
	code, err := client.EvdevCode(req.Key)
	if err != nil {
		return err
	}
	mods := make([]uint16, 0, len(req.Modifiers))
	for _, m := range req.Modifiers {
		mc, err := client.EvdevCode(m)
		if err != nil {
			return err
		}
		mods = append(mods, mc)
	}
	for _, mc := range mods {
		if err := client.SendKey(ctx, mc, true); err != nil {
			return err
		}
	}
	err = client.SendKey(ctx, code, true)
	if err == nil {
		err = client.SendKey(ctx, code, false)
	}
	for i := len(mods) - 1; i >= 0; i-- {
		_ = client.SendKey(ctx, mods[i], false)
	}
	return err
}

func (d *Driver) ConsoleType(ctx context.Context, name, text string) (int, error) {
	client, err := d.consoleClient(name)
	if err != nil {
		return 0, err
	}
	return typeViaClient(ctx, client, text)
}

func typeViaClient(ctx context.Context, client fyrun.ConsoleClient, text string) (int, error) {
	// Validate the entire input before sending any prefix, including for secrets.
	for _, r := range text {
		if _, _, ok := fyrun.ASCIIEvdevKey(r); !ok {
			return 0, errors.New("FyRun ARM64 VM use can only type US keyboard characters. For Chinese, enable a Pinyin input source in macOS and type the phonetic spelling. No text was sent.")
		}
	}
	typed := 0
	for _, r := range text {
		code, shift, _ := fyrun.ASCIIEvdevKey(r)
		if shift {
			if err := client.SendKey(ctx, evdevLShift, true); err != nil {
				return typed, err
			}
		}
		err := client.SendKey(ctx, code, true)
		if err == nil {
			err = client.SendKey(ctx, code, false)
		}
		if shift {
			_ = client.SendKey(ctx, evdevLShift, false)
		}
		if err != nil {
			return typed, err
		}
		typed++
	}
	return typed, nil
}
