package uishell

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uishell/app"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

func TestWindowConfiguration(t *testing.T) {
	s := &Shell{}
	a := &app.App{}
	opts := s.options(nil, a, "")
	if opts.SingleInstanceLock != nil || len(opts.Bind) != 1 || opts.Bind[0] != a || opts.AssetServer.Handler == nil {
		t.Fatal("invalid view ownership")
	}
	if !opts.DragAndDrop.EnableFileDrop || !opts.DragAndDrop.DisableWebViewDrop ||
		opts.Windows.Theme != windows.Dark || !opts.Windows.WebviewGpuIsDisabled || runtime.GOOS == "windows" && !opts.Frameless {
		t.Fatal("desktop settings differ")
	}
	if opts.OnStartup == nil || opts.OnDomReady == nil || opts.OnBeforeClose == nil || opts.OnShutdown == nil || opts.Windows.OnSuspend == nil || opts.Windows.OnResume == nil {
		t.Fatal("missing lifecycle callback")
	}
	const wantPath = `C:\Users\demo\AppData\Local\reims-go\webview2`
	optsWithPath := s.options(nil, a, wantPath)
	if optsWithPath.Windows.WebviewUserDataPath != wantPath {
		t.Fatalf("default Windows WebviewUserDataPath = %q, want %q", optsWithPath.Windows.WebviewUserDataPath, wantPath)
	}
	custom := &Shell{Windows: &windows.Options{Theme: windows.Dark}}
	customOpts := custom.options(nil, a, wantPath)
	if customOpts.Windows.WebviewUserDataPath != wantPath {
		t.Fatalf("custom Windows WebviewUserDataPath = %q, want %q", customOpts.Windows.WebviewUserDataPath, wantPath)
	}
}

func TestRejectMissingCoreIdentity(t *testing.T) {
	s := &Shell{Emit: func(context.Context, string, ...any) {}}
	if _, err := s.Connect(t.Context(), Credentials{}); !errors.Is(err, coreipc.ErrAuth) {
		t.Fatal(err)
	}
}

type nativeRecorder struct {
	uihost.UIHost
	last string
}

func (n *nativeRecorder) OpenDirectoryDialog(_ context.Context, o uihost.OpenDialogOptions) (string, error) {
	return o.Title, nil
}
func (n *nativeRecorder) SaveFileDialog(_ context.Context, o uihost.SaveDialogOptions) (string, error) {
	return o.DefaultFilename, nil
}
func (n *nativeRecorder) ClipboardGetText(context.Context) (string, error)   { return "clip", nil }
func (n *nativeRecorder) ClipboardSetText(_ context.Context, v string) error { n.last = v; return nil }
func (n *nativeRecorder) BrowserOpenURL(_ context.Context, v string)         { n.last = v }
func (n *nativeRecorder) WindowHide(context.Context)                         { n.last = "hide" }
func (n *nativeRecorder) WindowShow(context.Context)                         { n.last = "show" }
func (n *nativeRecorder) WindowIsMinimised(context.Context) bool             { return true }
func (n *nativeRecorder) WindowUnminimise(context.Context)                   { n.last = "restore" }
func (n *nativeRecorder) WindowReloadApp(context.Context)                    { n.last = "reload" }

func TestNativeHandlers(t *testing.T) {
	n := &nativeRecorder{}
	s := &Shell{Host: n, startup: make(chan struct{}), ctx: t.Context()}
	s.session = uihost.Attach(t.Context(), reloadHost{n, s}, nil)
	defer s.session.DetachUI()
	close(s.startup)
	for _, tc := range []struct {
		name        string
		input, want any
		last        string
	}{
		{"OpenDirectoryDialog", uihost.OpenDialogOptions{Title: "dir"}, "dir", ""},
		{"SaveFileDialog", uihost.SaveDialogOptions{DefaultFilename: "file"}, "file", ""},
		{"ClipboardGetText", nil, "clip", ""},
		{"ClipboardSetText", "set", nil, "set"},
		{"BrowserOpenURL", "https://example.com", nil, "https://example.com"},
		{"WindowHide", nil, nil, "hide"},
		{"WindowShow", nil, nil, "show"},
		{"WindowIsMinimised", nil, true, ""},
		{"WindowUnminimise", nil, nil, "restore"},
		{"WindowReloadApp", nil, nil, "reload"},
	} {
		n.last = ""
		raw, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.handle(t.Context(), nil, "ui/"+tc.name, raw)
		if err != nil || result != tc.want || n.last != tc.last {
			t.Fatalf("%s: %v %q %v", tc.name, result, n.last, err)
		}
	}
	if _, err := s.handle(t.Context(), nil, "ui/Quit", json.RawMessage("null")); !errors.Is(err, coreipc.ErrProtocol) {
		t.Fatal(err)
	}
	if _, err := s.handle(t.Context(), nil, "GetState", nil); !errors.Is(err, coreipc.ErrMethodNotFound) {
		t.Fatal(err)
	}
}
