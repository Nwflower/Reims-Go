package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"strings"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/thumb"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const computerUsePreviewWidth = 1280
const computerUseMaxImageWidth = 2560
const computerUseMinImageWidth = 64
const computerUseMaxTextRunes = 4000

// handleComputerUseTypeSecret types one of the calling plugin's own settings
// into a VM the user authorized that plugin to access. The host never returns
// the value, so a plugin can use a secret it stored without ever reading it.
// The method is open to every plugin that holds qmp:write; the user's per-VM
// access consent is the only gate, and the audit log records the setting name
// and its length.
func (a *App) handleComputerUseTypeSecret(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.TypeSecretParams](mgr, pluginID, "host/console.typeSecret", raw)
	if err != nil {
		return nil, err
	}
	settingName := strings.TrimSpace(req.Setting)
	if settingName == "" {
		return nil, errors.New("secret setting name is required")
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	if mgr == nil {
		return nil, errors.New("plugin manager is unavailable")
	}
	secret, err := a.computerUseSecretSetting(mgr, pluginID, vm, settingName)
	if err != nil {
		if errors.Is(err, plugin.ErrSecretEmpty) {
			return nil, a.computerUseHostError("secret_missing", "err.computer_use.secret_missing", i18n.Vars{"name": vm.Name})
		}
		return nil, err
	}
	defer func() { secret = "" }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !a.computerUseVMAccessEnabled(mgr, pluginID, vm.Ref().Key()) {
		return nil, a.computerUseHostError("not_authorized", "err.computer_use.access_disabled", i18n.Vars{"name": vm.Name})
	}
	runeCount := utf8.RuneCountInString(secret)
	if len(secret) == 0 || runeCount > computerUseMaxTextRunes {
		return nil, errors.New("secret must contain between 1 and 4000 characters")
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	var count int
	if route.kind == consoleRouteDriver {
		count, err = route.console.ConsoleType(callCtx, vm.Name, secret)
	} else {
		service, svcErr := a.computerUseService()
		if svcErr != nil {
			return nil, svcErr
		}
		count, err = service.TypeText(callCtx, vm.Directory, secret, nil)
	}
	if err != nil {
		return nil, err
	}
	if mgr.Broker() != nil {
		mgr.Broker().Audit(pluginID, "TYPE_SECRET", fmt.Sprintf("setting=%s len=%d", settingName, runeCount))
	}
	return pluginproto.CharactersResult{Characters: count}, nil
}

// computerUseRegion is a rectangle in source-frame pixels.
type computerUseRegion struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// computerUseRegionFrame cuts region from a full-resolution frame, clipped to
// the screen, and shrinks the cut to at most maxWidth pixels wide. It returns
// the region that was actually used.
func computerUseRegionFrame(full image.Image, region computerUseRegion, maxWidth int) (image.Image, computerUseRegion, error) {
	area := image.Rect(region.X, region.Y, region.X+region.Width, region.Y+region.Height).Intersect(full.Bounds())
	if area.Empty() {
		return nil, computerUseRegion{}, errors.New("region does not intersect the screen")
	}
	sub, ok := full.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		return nil, computerUseRegion{}, errors.New("screen frame cannot be cropped")
	}
	applied := computerUseRegion{X: area.Min.X, Y: area.Min.Y, Width: area.Dx(), Height: area.Dy()}
	return thumb.Scale(sub.SubImage(area), maxWidth), applied, nil
}

// computerUseRegionToSource maps a region given in a refW x refH image of the
// screen onto the source frame, widening it outward so no selected pixel is
// lost to rounding.
func computerUseRegionToSource(region computerUseRegion, refW, refH int, source image.Point) computerUseRegion {
	if refW <= 0 || refH <= 0 {
		return region
	}
	x0 := region.X * source.X / refW
	y0 := region.Y * source.Y / refH
	x1 := ((region.X+region.Width)*source.X + refW - 1) / refW
	y1 := ((region.Y+region.Height)*source.Y + refH - 1) / refH
	return computerUseRegion{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}

// computerUseScreenshotWidth returns the width the returned image is scaled
// to. A request outside the supported range is brought into it rather than
// refused, so a caller that asks for more than the host encodes still gets a
// usable frame.
func computerUseScreenshotWidth(requested int) int {
	if requested == 0 {
		return computerUsePreviewWidth
	}
	return min(max(requested, computerUseMinImageWidth), computerUseMaxImageWidth)
}

func (a *App) handleComputerUseScreenshot(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.ScreenshotParams](mgr, pluginID, "host/console.screenshot", raw)
	if err != nil {
		return nil, err
	}
	outFormat := strings.ToLower(strings.TrimSpace(req.Format))
	if outFormat == "" {
		outFormat = "jpeg"
	}
	if outFormat != "jpeg" && outFormat != "png" {
		return nil, fmt.Errorf("unsupported screenshot format %q (want jpeg or png)", req.Format)
	}
	if req.Region != nil && (req.Region.Width <= 0 || req.Region.Height <= 0) {
		return nil, errors.New("region width and height must be positive")
	}
	if req.MaxEdge != nil && (*req.MaxEdge < 0 || *req.MaxEdge > 16384) {
		return nil, fmt.Errorf("invalid max_edge %d", *req.MaxEdge)
	}
	maxWidth := computerUseScreenshotWidth(req.MaxWidth)

	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, false)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()

	// A region is cut from the full-resolution frame, so the driver must not
	// shrink it first.
	captureEdge := maxWidth
	if req.MaxEdge != nil {
		captureEdge = *req.MaxEdge
	}
	if req.Region != nil {
		captureEdge = 0
	}
	path, frameFormat, cleanup, err := a.consoleCapture(callCtx, route, captureEdge)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	sourceSize, err := thumb.Size(path, frameFormat)
	if err != nil {
		return nil, err
	}

	var (
		frame image.Image
		blank bool
	)
	mimeType := "image/jpeg"
	if outFormat == "png" {
		mimeType = "image/png"
	}
	result := pluginproto.ScreenshotResult{
		MIMEType: mimeType, SourceWidth: sourceSize.X, SourceHeight: sourceSize.Y,
	}
	if req.MaxEdge != nil {
		var cropRect *image.Rectangle
		if req.Region != nil {
			mapped := computerUseRegionToSource(computerUseRegion{
				X: req.Region.X, Y: req.Region.Y, Width: req.Region.Width, Height: req.Region.Height,
			}, req.Width, req.Height, sourceSize)
			r := image.Rect(mapped.X, mapped.Y, mapped.X+mapped.Width, mapped.Y+mapped.Height)
			cropRect = &r
		}
		var actualCrop image.Rectangle
		frame, actualCrop, blank, err = thumb.LoadRegionFrame(path, frameFormat, cropRect, *req.MaxEdge)
		if err != nil {
			return nil, err
		}
		if cropRect != nil {
			result.Region = &pluginproto.Region{
				X: actualCrop.Min.X, Y: actualCrop.Min.Y,
				Width: actualCrop.Dx(), Height: actualCrop.Dy(),
			}
		}
	} else if req.Region == nil {
		// A blank frame is a normal screen state during boot, login and display
		// switches. Return it with a flag so pollers can keep waiting through it.
		frame, blank, err = thumb.LoadPreviewFrame(path, frameFormat, maxWidth)
		if err != nil {
			return nil, err
		}
	} else if req.MaxWidth == 0 && outFormat == "png" {
		mapped := computerUseRegionToSource(computerUseRegion{
			X: req.Region.X, Y: req.Region.Y, Width: req.Region.Width, Height: req.Region.Height,
		}, req.Width, req.Height, sourceSize)
		r := image.Rect(mapped.X, mapped.Y, mapped.X+mapped.Width, mapped.Y+mapped.Height)
		var actualCrop image.Rectangle
		frame, actualCrop, blank, err = thumb.LoadRegionFrame(path, frameFormat, &r, 0)
		if err != nil {
			return nil, err
		}
		result.Region = &pluginproto.Region{
			X: actualCrop.Min.X, Y: actualCrop.Min.Y,
			Width: actualCrop.Dx(), Height: actualCrop.Dy(),
		}
	} else {
		full, err := thumb.Load(path, frameFormat)
		if err != nil {
			return nil, err
		}
		var applied computerUseRegion
		region := computerUseRegionToSource(computerUseRegion{
			X: req.Region.X, Y: req.Region.Y, Width: req.Region.Width, Height: req.Region.Height,
		}, req.Width, req.Height, full.Bounds().Size())
		result.SourceWidth, result.SourceHeight = full.Bounds().Dx(), full.Bounds().Dy()
		frame, applied, err = computerUseRegionFrame(full, region, maxWidth)
		if err != nil {
			return nil, err
		}
		blank = thumb.Blank(full)
		result.Region = &pluginproto.Region{X: applied.X, Y: applied.Y, Width: applied.Width, Height: applied.Height}
	}
	var encoded []byte
	if outFormat == "png" {
		encoded, err = thumb.PNG(frame)
	} else {
		encoded, err = thumb.JPEG(frame, 84)
	}
	if err != nil {
		return nil, err
	}
	bounds := frame.Bounds()
	result.Width = bounds.Dx()
	result.Height = bounds.Dy()
	result.Blank = blank
	result.Data = base64.StdEncoding.EncodeToString(encoded)
	return result, nil
}

// computerUseHeldButtons normalizes the pointer buttons of a held gesture the
// way consoleRelease does, so the ledger records what will be lifted later.
func computerUseHeldButtons(buttons []string) ([]string, error) {
	return normalizeReleaseButtons(buttons)
}

func (a *App) handleComputerUsePointer(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.PointerParams](mgr, pluginID, "host/console.pointer", raw)
	if err != nil {
		return nil, err
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	// A button left down stays down in the guest until a release arrives, so
	// the host records it on both console kinds and can lift it if the plugin
	// goes away.
	held := req.Action == "button" && req.Down != nil
	button := ""
	if held {
		names, err := computerUseHeldButtons([]string{req.Button})
		if err != nil {
			return nil, err
		}
		button = names[0]
		if *req.Down {
			a.noteHeldButton(pluginID, vm.Ref().Key(), button, true)
		}
	}
	if err := a.consolePointer(callCtx, route, driver.ConsolePointerRequest{
		Action: req.Action, X: req.X, Y: req.Y, Width: req.Width, Height: req.Height,
		Button: req.Button, Down: req.Down, Delta: req.Delta, Horizontal: req.Horizontal,
	}); err != nil {
		return nil, err
	}
	if held && !*req.Down {
		a.noteHeldButton(pluginID, vm.Ref().Key(), button, false)
	}
	return pluginproto.OKResult{OK: true}, nil
}

func (a *App) handleComputerUseKey(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.KeyParams](mgr, pluginID, "host/console.key", raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Key) == "" {
		return nil, errors.New("key is required")
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	if req.Down == nil {
		if err := a.consoleKey(callCtx, route, req.Key, req.Modifiers); err != nil {
			return nil, err
		}
		return pluginproto.OKResult{OK: true}, nil
	}
	// A held key may carry modifiers: each one is held or released with it, so
	// a caller can hold Command and click without a second round trip.
	names := append([]string{req.Key}, req.Modifiers...)
	codes := make([]string, 0, len(names))
	for _, name := range names {
		code, err := console.NormalizeHeldKey(name)
		if err != nil {
			return nil, err
		}
		codes = append(codes, code)
	}
	// Record a press before sending it: a call that never returns still left
	// the key down, and the fallback release has to know about it.
	if *req.Down {
		for _, code := range codes {
			a.noteHeldKey(pluginID, vm.Ref().Key(), code, true)
		}
	}
	for _, code := range codes {
		if err := a.consoleKeyState(callCtx, route, code, *req.Down); err != nil {
			return nil, err
		}
	}
	if !*req.Down {
		for _, code := range codes {
			a.noteHeldKey(pluginID, vm.Ref().Key(), code, false)
		}
	}
	return pluginproto.OKResult{OK: true}, nil
}

// handleComputerUseRelease lifts the given keys and pointer buttons in one
// report, so a client that stops mid-gesture never leaves input held.
func (a *App) handleComputerUseRelease(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.ReleaseParams](mgr, pluginID, "host/console.release", raw)
	if err != nil {
		return nil, err
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, false)
	if err != nil {
		return nil, err
	}
	if err := a.consoleRelease(ctx, route, req.Keys, req.Buttons); err != nil {
		return nil, err
	}
	// Whatever the caller lifted is no longer held on the host's books either.
	codes := make([]string, 0, len(req.Keys))
	for _, key := range req.Keys {
		if code, err := console.NormalizeHeldKey(key); err == nil {
			codes = append(codes, code)
		}
	}
	buttons, _ := computerUseHeldButtons(req.Buttons)
	a.dropHeld(pluginID, vm.Ref().Key(), codes, buttons)
	return pluginproto.OKResult{OK: true}, nil
}

func (a *App) handleComputerUseType(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, pluginID string) (any, error) {
	req, err := decodeHostParams[pluginproto.TypeParams](mgr, pluginID, "host/console.type", raw)
	if err != nil {
		return nil, err
	}
	if len(req.Text) == 0 || !utf8.ValidString(req.Text) {
		return nil, errors.New("text must be non-empty valid UTF-8")
	}
	if utf8.RuneCountInString(req.Text) > computerUseMaxTextRunes {
		return nil, fmt.Errorf("text exceeds %d characters", computerUseMaxTextRunes)
	}
	vm, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, true)
	if err != nil {
		return nil, err
	}
	if route.kind == consoleRouteQMP {
		// Typing below uses the host's own console; agents need the plugin on.
		if _, err := a.computerUseService(); err != nil {
			return nil, err
		}
	}
	callCtx, cancelCall := a.withSessionContext(ctx, vm.Ref().Key())
	defer cancelCall()
	if err := callCtx.Err(); err != nil {
		return nil, err
	}
	n, err := a.injectTextIntoVMForDriver(vm.DriverID, vm.Name, vm.Directory, req.Text, false, true)
	if err != nil {
		return nil, err
	}
	return pluginproto.CharactersResult{Characters: n}, nil
}
