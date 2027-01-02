package uishell

import (
	"context"
	"encoding/json"

	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/uihost"
)

// coreipc invokes handlers on bounded workers, never on the pipe reader.
// Wails marshals native calls to its window thread using the startup context.
// A native dialog can outlive its RPC. Drop a late result after cancellation.
func (s *Shell) handle(ctx context.Context, c *coreipc.Conn, method string, raw json.RawMessage) (any, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.startup:
	}
	if s.exiting.Load() {
		return nil, uihost.ErrDetached
	}
	ui, cancel := context.WithCancel(s.ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	var text string
	switch method {
	case "ui/OpenFileDialog", "ui/OpenDirectoryDialog":
		var opts uihost.OpenDialogOptions
		if err := json.Unmarshal(raw, &opts); err != nil {
			return nil, err
		}
		if method == "ui/OpenFileDialog" {
			return s.Host.OpenFileDialog(ui, opts)
		}
		return s.Host.OpenDirectoryDialog(ui, opts)
	case "ui/SaveFileDialog":
		var opts uihost.SaveDialogOptions
		if err := json.Unmarshal(raw, &opts); err != nil {
			return nil, err
		}
		return s.Host.SaveFileDialog(ui, opts)
	case "ui/ClipboardGetText":
		return s.Host.ClipboardGetText(ui)
	case "ui/ClipboardSetText", "ui/BrowserOpenURL":
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		if method == "ui/ClipboardSetText" {
			return nil, s.Host.ClipboardSetText(ui, text)
		}
		s.Host.BrowserOpenURL(ui, text)
	case "ui/WindowHide":
		s.hidden.Store(true)
		s.Host.WindowHide(ui)
	case "ui/WindowShow":
		s.hidden.Store(false)
		s.Host.WindowShow(ui)
	case "ui/WindowUnminimise":
		s.Host.WindowUnminimise(ui)
	case "ui/WindowIsMinimised":
		return s.Host.WindowIsMinimised(ui), nil
	case "ui/WindowReloadApp":
		s.session.WindowReloadApp()
	case "ui/Quit":
		if json.Unmarshal(raw, &text) != nil || (text != protocol.Detach && text != protocol.QuitCore) {
			return nil, coreipc.ErrProtocol
		}
		go s.exit()
	case protocol.DeliverEvent:
		var e protocol.Event
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		p := s.page.Load()
		if p == nil || !p.ready.Load() || e.Page != p.id {
			return false, nil
		}
		s.Emit(ui, e.Name, e.Args...)
		return true, nil
	default:
		return nil, coreipc.ErrMethodNotFound
	}
	return nil, nil
}
