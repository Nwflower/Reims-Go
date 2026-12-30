package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/service/guestlink"
)

func validateHostDropPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" || strings.ContainsRune(raw, 0) ||
		strings.HasPrefix(strings.ReplaceAll(raw, "\\", "/"), "//") || !filepath.IsAbs(raw) {
		return "", fmt.Errorf("%w: expected an absolute local path", guesttools.ErrInvalidHostDrop)
	}
	clean := filepath.Clean(raw)
	st, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("%w: %v", guesttools.ErrInvalidHostDrop, err)
	}
	if guesttools.IsDropSymlink(st) {
		return "", fmt.Errorf("%w: symbolic link", guesttools.ErrInvalidHostDrop)
	}
	return clean, nil
}

func uniqueDropEntryName(used map[string]struct{}, base string, isDir bool) string {
	name, _ := guestlink.AllocUniqueDropName(base, !isDir, func(candidate string) (bool, error) {
		if _, exists := used[candidate]; exists {
			return false, nil
		}
		used[candidate] = struct{}{}
		return true, nil
	})
	return name
}

// A nonempty delivery mode means the guest may already have consumed
// the text. Never type it a second time on timeout or cancellation.
func windowTextFallback(ctx context.Context, mode string, err error) bool {
	return mode == "" && ctx.Err() == nil && errors.Is(err, guesttools.ErrGuestToolsNotConnected)
}

func (a *App) bindGuestCallbacks(srv *guesttools.Server, root guestRoot) {
	srv.SetHostDropHandler(func(ctx context.Context, key, name string, req guesttools.HostDropRequest) (guesttools.HostDropResult, error) {
		return a.receiveDrop(ctx, guestRegistration{root, srv}, key, name, req)
	})
	srv.SetHostTextHandler(func(ctx context.Context, key, name, text string) {
		if mgr := a.currentPlugins().pluginMgr; mgr != nil && !mgr.Registry().IsActive(builtin.IDInput) {
			return
		}
		if _, ok := root.snapshot(a, srv); !ok || ctx.Err() != nil {
			return
		}
		vm, err := a.resolveVMInfoContext(ctx, builtin.IDDriverReimsMacOS, name)
		if err != nil || vm.State != "running" || vm.Directory == "" {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		valid := func() bool {
			_, ok := root.snapshot(a, srv)
			return ok && srv.PublishRequest(ctx, key, func() error { return ctx.Err() }) == nil
		}
		if !valid() {
			return
		}
		use := a.computerUseInternalService()
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		if !isControlOnlyText(text) {
			mode, err := srv.InjectText(ctx, key, text, func(c context.Context) error {
				if !valid() || c.Err() != nil {
					return context.Canceled
				}
				return use.SendPasteShortcutCombo(c, vm.Directory, "")
			})
			if !windowTextFallback(ctx, mode, err) {
				return
			}
		}
		if valid() {
			_, _ = use.TypeText(ctx, vm.Directory, text, nil)
		}
	})
}

func (a *App) receiveDrop(ctx context.Context, reg guestRegistration, vmKey, name string, req guesttools.HostDropRequest) (guesttools.HostDropResult, error) {
	var id [16]byte
	rand.Read(id[:])
	result := guesttools.HostDropResult{
		DropID: hex.EncodeToString(id[:]), Delivered: []string{},
	}
	srv := reg.srv
	delivery := guestlink.Delivery{Ctx: ctx, Lock: &a.net.hostDropPublishMu, Publish: func(fn func() error) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.cfg == nil || a.shell.shuttingDown || a.shell.dataRootGen != reg.gen || a.cfg.DataRoot != reg.path || a.guestTools != srv {
			return context.Canceled
		}
		if srv == nil {
			return context.Canceled
		}
		return srv.PublishRequest(ctx, vmKey, fn)
	}}
	if _, ok := reg.snapshot(a, srv); !ok {
		return result, context.Canceled
	}
	hasListener := srv != nil && srv.HasDropEventListener(vmKey)
	event := guesttools.DropEvent{
		DropID: result.DropID, DisplayIndex: req.DisplayIndex, NormX: req.NormX,
		NormY: req.NormY, InImage: req.InImage,
	}
	if req.Text != "" {
		result.Mode = "text_ignored"
		event.Kind, event.Text = "text", req.Text
		if hasListener && srv.EnqueueRequestDrop(ctx, vmKey, event) {
			result.Mode = "l2_text"
		}
		return result, nil
	}
	paths := make([]string, 0, len(req.Paths))
	for _, raw := range req.Paths {
		path, err := validateHostDropPath(raw)
		if err != nil {
			return result, err
		}
		paths = append(paths, path)
	}
	if hasListener {
		used := make(map[string]struct{})
		var entries []guesttools.DropShareEntry
		for _, path := range paths {
			st, err := os.Lstat(path)
			if err != nil {
				return result, err
			}
			base := filepath.Base(path)
			if !guestlink.DropSegment(base) || guesttools.IsDropSymlink(st) || (!st.IsDir() && !st.Mode().IsRegular()) {
				result.Skipped = append(result.Skipped, base)
				continue
			}
			alias := uniqueDropEntryName(used, base, st.IsDir())
			entries = append(entries, guesttools.DropShareEntry{Name: alias, HostPath: path, IsDir: st.IsDir()})
			result.Delivered = append(result.Delivered, alias)
		}
		if len(entries) > 0 {
			if !srv.RegisterRequestShare(ctx, vmKey, result.DropID, entries) {
				result.Delivered = []string{}
				return result, errors.New("could not register drop share")
			}
			event.Kind, event.WebDAVDrop = "files", true
			event.Items, event.TargetPaths = result.Delivered, result.Delivered
			if !srv.EnqueueRequestDrop(ctx, vmKey, event) {
				srv.RevokeDropShare(vmKey, result.DropID)
				result.Delivered = []string{}
				return result, errors.New("could not enqueue file drop")
			}
			result.Mode = "l2_webdav"
		}
		return result, nil
	}

	result.Mode = "l1_share"
	var total int64
	var fileCount int
	sharedDir := reg.sharedDir(name)
	for _, path := range paths {
		st, err := os.Lstat(path)
		if err != nil {
			return result, err
		}
		base := filepath.Base(path)
		if !guestlink.DropSegment(base) || guesttools.IsDropSymlink(st) || fileCount >= guestlink.MaxHostDropFolderFiles {
			result.Skipped = append(result.Skipped, base)
			continue
		}
		if st.IsDir() {
			folder, nested, size, err := delivery.StageFolder(sharedDir, path, guestlink.MaxHostDropFolderFiles-fileCount, guestlink.MaxHostDropTotalBytes-total)
			if err != nil {
				return result, err
			}
			if len(nested) == 0 {
				result.Skipped = append(result.Skipped, base)
				continue
			}
			total += size
			result.Delivered = append(result.Delivered, folder)
			fileCount += len(nested)
			continue
		}
		if !st.Mode().IsRegular() {
			result.Skipped = append(result.Skipped, base)
			continue
		}
		delivered, size, err := delivery.DeliverFile(sharedDir, path, st, min(guestlink.MaxHostDropFileBytes, guestlink.MaxHostDropTotalBytes-total))
		if errors.Is(err, guestlink.ErrDropSize) {
			a.emitVMLog(name, fmt.Sprintf("Skipped %s: host drop size limit exceeded", base))
			result.Skipped = append(result.Skipped, base)
			continue
		}
		if err != nil {
			return result, err
		}
		total += size
		fileCount++
		result.Delivered = append(result.Delivered, delivered)
	}
	a.emitVMLog(name, fmt.Sprintf("Host drop %s: delivered %d, skipped %d", result.DropID, len(result.Delivered), len(result.Skipped)))
	if len(result.Delivered) > 0 {
		a.emit("reims:host-drop", map[string]any{
			"vm": name, "drop_id": result.DropID, "delivered": result.Delivered, "skipped": result.Skipped, "mode": result.Mode,
		})
	}
	return result, nil
}

func (a *App) currentGuestToolsServer() *guesttools.Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.guestTools
}

func (a *App) handleHostDropPaste(ctx context.Context, vmKey, name, dropID string, displayIndex int, normX, normY float64, activateClick bool, commandKey string, focusWait time.Duration) error {
	if _, running := a.currentVMPID(ctx, name); !running {
		return fmt.Errorf("%s is not running", name)
	}
	d, err := a.GetVMDetail(name)
	if err != nil {
		return err
	}
	return a.computerUseInternalService().SendAbsoluteClickAndPaste(ctx, d.Directory, normX, normY, activateClick, commandKey, focusWait)
}

func (a *App) handleHostDropAck(vmKey, name string, ack guesttools.DropEventAck) {
	revoke := ack.Status == "placed" || ack.Status == "cancelled" || ack.Status == "failed"
	if srv := a.currentGuestToolsServer(); srv != nil && revoke {
		srv.RevokeDropShare(vmKey, ack.DropID)
	}
	a.emitVMLog(name, fmt.Sprintf("Host drop %s: %s (%s)", ack.DropID, ack.Status, ack.TargetKind))
	if ack.Status != "cancelled" {
		a.emit("reims:host-drop-ack", map[string]any{
			"vm": name, "drop_id": ack.DropID, "status": ack.Status, "target_kind": ack.TargetKind,
			"target_label": ack.TargetLabel, "placed_names": ack.PlacedNames, "error": ack.Error,
		})
	}
}
