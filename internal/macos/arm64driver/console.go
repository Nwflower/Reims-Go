package arm64driver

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
	cur := img
	if region != nil {
		if region.Width <= 0 || region.Height <= 0 || region.X < 0 || region.Y < 0 {
			return 0, 0, 0, 0, fmt.Errorf("invalid screenshot region %+v", *region)
		}
		crop := image.Rect(
			bounds.Min.X+region.X, bounds.Min.Y+region.Y,
			bounds.Min.X+region.X+region.Width, bounds.Min.Y+region.Y+region.Height,
		).Intersect(bounds)
		if crop.Empty() {
			return 0, 0, 0, 0, fmt.Errorf("screenshot region outside %dx%d frame", srcW, srcH)
		}
		dst := image.NewNRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
		draw.Draw(dst, dst.Bounds(), cur, crop.Min, draw.Src)
		cur = dst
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

func (d *Driver) ConsolePointer(ctx context.Context, name string, req driver.ConsolePointerRequest) error {
	client, err := d.consoleClient(name)
	if err != nil {
		return err
	}
	return pointerViaClient(ctx, client, req)
}

func pointerViaClient(ctx context.Context, client fyrun.ConsoleClient, req driver.ConsolePointerRequest) error {
	w, h := req.Width, req.Height
	if w <= 0 || h <= 0 {
		if info, err := client.DisplayInfo(ctx); err == nil && info.Width > 0 && info.Height > 0 {
			w, h = int(info.Width), int(info.Height)
		}
	}
	if w <= 0 || h <= 0 {
		w, h = 1280, 720
	}
	absX := scaleTabletCoord(req.X, w)
	absY := scaleTabletCoord(req.Y, h)
	mask := pointerButtonMask(req.Button)

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "move":
		return client.SendPointer(ctx, absX, absY, 0, 0)
	case "button":
		buttons := uint8(0)
		if req.Down == nil || *req.Down {
			buttons = mask
		}
		return client.SendPointer(ctx, absX, absY, buttons, 0)
	case "click":
		if mask == 0 {
			mask = 1
		}
		if err := client.SendPointer(ctx, absX, absY, mask, 0); err != nil {
			return err
		}
		time.Sleep(25 * time.Millisecond)
		return client.SendPointer(ctx, absX, absY, 0, 0)
	case "scroll":
		return client.SendPointer(ctx, absX, absY, 0, int32(req.Delta))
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
	typed := 0
	for _, r := range text {
		code, shift, ok := fyrun.ASCIIEvdevKey(r)
		if !ok {
			return typed, fmt.Errorf("unsupported character %q for ARM64 evdev typing", r)
		}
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
