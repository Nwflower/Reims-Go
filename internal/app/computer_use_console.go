package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/internal/service/vmuse/agent"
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
	secret, err := a.computerUseSecretSetting(ctx, mgr, pluginID, vm, settingName)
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
	callCtx, cancelCall := consoleContext(a, ctx, route)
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
	outFormat, err := vmuse.ValidateShot(req)
	if err != nil {
		return nil, err
	}
	maxWidth := computerUseScreenshotWidth(req.MaxWidth)

	_, route, err := a.resolveComputerUseVM(ctx, mgr, pluginID, req.VM, false)
	if err != nil {
		return nil, err
	}
	callCtx, cancelCall := consoleContext(a, ctx, route)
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
	out, err := vmuse.Screenshot(callCtx, req, path, frameFormat, outFormat, maxWidth, route.guard.Instance, vmuse.MaxImageBytes)
	if err == nil {
		err = route.guard.Verify(callCtx)
		if err == nil && mgr != nil {
			err = agent.CheckPermissions(mgr, pluginID, []string{"vm:screen"})
		}
	}
	if err != nil {
		return nil, err
	}
	return out, nil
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
	callCtx, cancelCall := consoleContext(a, ctx, route)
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
			a.noteHeldButton(pluginID, vm.Ref().Key(), button, true, route)
		}
	}
	if err := a.consolePointer(callCtx, route, driver.ConsolePointerRequest{
		Action: req.Action, X: req.X, Y: req.Y, Width: req.Width, Height: req.Height,
		Button: req.Button, Down: req.Down, Delta: req.Delta, Horizontal: req.Horizontal,
	}); err != nil {
		return nil, err
	}
	if held && !*req.Down {
		a.noteHeldButton(pluginID, vm.Ref().Key(), button, false, route)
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
	callCtx, cancelCall := consoleContext(a, ctx, route)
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
			a.noteHeldKey(pluginID, vm.Ref().Key(), code, true, route)
		}
	}
	for _, code := range codes {
		if err := a.consoleKeyState(callCtx, route, code, *req.Down); err != nil {
			return nil, err
		}
	}
	if !*req.Down {
		for _, code := range codes {
			a.noteHeldKey(pluginID, vm.Ref().Key(), code, false, route)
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
	call, cancel := consoleContext(a, ctx, route)
	defer cancel()
	if err := a.consoleRelease(call, route, req.Keys, req.Buttons); err != nil {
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
	a.dropHeld(pluginID, vm.Ref().Key(), codes, buttons, route.binding)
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
	callCtx, cancelCall := consoleContext(a, ctx, route)
	defer cancelCall()
	if err := callCtx.Err(); err != nil {
		return nil, err
	}
	n, err := a.injectTextIntoVMForDriver(callCtx, vm.DriverID, vm.Name, vm.Directory, req.Text, false, true)
	if err != nil {
		return nil, err
	}
	return pluginproto.CharactersResult{Characters: n}, nil
}

func (h vmHost) batch(ctx context.Context, raw json.RawMessage, mgr *plugin.Manager, id string) (any, error) {
	req, err := pluginproto.DecodeParams[pluginproto.ConsoleBatchParams]("host/console.batch", raw, true)
	if err != nil {
		return nil, &plugin.RPCError{Code: plugin.RPCInvalidParams, Message: err.Error()}
	}
	plan, err := vmuse.Compile(req)
	if err != nil {
		return nil, &plugin.RPCError{Code: plugin.RPCInvalidParams, Message: err.Error()}
	}
	perms := plan.Permissions()
	if err := agent.CheckPermissions(mgr, id, perms); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a := h.app
	svc, err := a.computerUseService()
	if err != nil {
		return nil, err
	}
	m, ok := svc.(*console.Manager)
	charge := func() error { return mgr.Broker().AuthorizeAll(id, "host/console.batch", perms) }
	vm, route, err := a.resolveAdmittedConsole(ctx, mgr, id, req.VM, plan.Write, func(r consoleRoute) error {
		if !ok || r.kind != consoleRouteQMP || r.binding.Token == "" {
			return errors.New("batch requires a verified local QMP instance")
		}
		return charge()
	})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	dir := a.cfg.TempDir()
	a.mu.Unlock()
	call, cancel := consoleContext(a, ctx, route)
	defer cancel()
	guard := route.guard
	guard.Charge, guard.FirstCharged = charge, true
	guard.Verify = func(c context.Context) error {
		if err := agent.CheckPermissions(mgr, id, perms); err != nil {
			return err
		}
		if current, err := a.computerUseService(); err != nil || current != m {
			return errors.New("console service changed")
		}
		return route.guard.Verify(c)
	}
	var out pluginproto.ConsoleBatchResult
	err = m.WithSession(call, vm.Directory, func(s *console.Session) error {
		var runErr error
		out, runErr = plan.Run(s, dir, guard)
		return runErr
	})
	if out.OperationID == "" {
		return nil, err
	}
	if err == nil {
		err = guard.Verify(call)
	}
	if call.Err() != nil {
		err = call.Err()
	}
	if err != nil {
		out.Frames = nil
		out.Error = vmuse.BatchFailure(err, out.ReleaseState)
		mgr.Broker().Audit(id, "CONSOLE_BATCH_INTERRUPTED", out.ReleaseState)
	}
	return out, nil
}
