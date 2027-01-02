// Package uishell runs a single --desktop-ui view. It owns no application,
// tray, single-instance lock or durable state.
package uishell

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uihost/wailsadapter"
	"github.com/Nwflower/reims-go/internal/uishell/app"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

// Credentials must be inherited privately, never parsed from command-line flags.
type Credentials struct {
	Endpoint            string
	Token               coreipc.Token
	AssetToken          coreipc.Token
	Core                coreipc.Peer
	WebviewUserDataPath string `json:"WebviewUserDataPath,omitempty"`
}

type Shell struct {
	Windows      *windows.Options
	CoreWatchdog bool // The managed Core owns probes and reload decisions.
	// Supply the existing Wails adapter's EventsEmit method at the desktop
	// composition root. Only Core chooses application events to relay.
	Emit                   func(context.Context, string, ...any)
	Host                   uihost.UIHost
	conn                   *coreipc.Conn
	assets                 coreipc.AssetProxyHandler
	startup                chan struct{}
	ctx                    context.Context
	session                *uihost.Session
	hidden, asked, exiting atomic.Bool
	stop                   func() bool
	once                   sync.Once
	page                   atomic.Pointer[page]
}

func (s *Shell) Connect(ctx context.Context, credentials Credentials) (*app.App, error) {
	if s.Emit == nil {
		return nil, errors.New("uishell: missing desktop event sink")
	}
	peer := credentials.Core
	if peer.PID <= 0 || runtime.GOOS == "windows" && peer.CreateTime100ns <= 0 {
		return nil, coreipc.ErrAuth
	}
	peer.Role = "core"
	if s.Host == nil {
		s.Host = wailsadapter.New()
	}
	s.startup = make(chan struct{})
	cfg := coreipc.Config{Token: credentials.Token, Role: "ui", Expected: peer, Handle: s.handle, OnEvent: s.event}
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := cfg.Dial(dial, credentials.Endpoint)
	if err != nil {
		return nil, err
	}
	s.conn = c
	var challenge coreipc.Token
	challenge.Generate()
	var sealed []byte
	if err = c.Call(dial, protocol.Connect, challenge, &sealed); err != nil {
		c.Close()
		return nil, err
	}
	ep, err := protocol.Open(credentials.Token, challenge, sealed)
	if err != nil || credentials.AssetToken != (coreipc.Token{}) && credentials.AssetToken != ep.Token || s.assets.Update(ep) != nil {
		c.Close()
		return nil, coreipc.ErrAuth
	}
	s.stop = context.AfterFunc(ctx, func() { c.Close() })
	return app.New(c, &s.assets), nil
}

func (s *Shell) Run(ctx context.Context, credentials Credentials, assets fs.FS) error {
	proxy, err := s.Connect(ctx, credentials)
	if err != nil {
		return err
	}
	defer s.Close()
	return wails.Run(s.options(assets, proxy, credentials.WebviewUserDataPath))
}

func (s *Shell) options(assets fs.FS, proxy *app.App, webviewUserDataPath string) *options.App {
	opts := &options.App{
		Title: "Reims-Go", Width: 1280, Height: 820, MinWidth: 960, MinHeight: 640,
		Frameless:        !host.Platform().NativeTitleBar,
		Mac:              &mac.Options{TitleBar: mac.TitleBarHidden()},
		BackgroundColour: &options.RGBA{R: 28, G: 28, B: 30, A: 255},
		Windows: &windows.Options{
			Theme: windows.Dark, WebviewGpuIsDisabled: true,
			CustomTheme: &windows.ThemeSettings{
				DarkModeTitleBar:  windows.RGB(28, 28, 30),
				DarkModeTitleText: windows.RGB(245, 245, 247),
				DarkModeBorder:    windows.RGB(58, 58, 62),
			},
			OnSuspend: func() { s.suspend(true) }, OnResume: func() { s.suspend(false) },
		},
		DragAndDrop: &options.DragAndDrop{EnableFileDrop: true, DisableWebViewDrop: true, CSSDropProperty: "--wails-drop-target", CSSDropValue: "drop"},
		AssetServer: &assetserver.Options{Assets: assets, Handler: WailsAssets(proxy.PluginAssetHandler())},
		Bind:        []any{proxy},
		OnStartup: func(ctx context.Context) {
			if err := host.GuardDialogFocus(); err != nil {
				log.Print(err)
			}
			s.Startup(ctx)
		},
		OnDomReady: func(ctx context.Context) {
			p := s.beginPage()
			go func() {
				if err := s.probe(ctx, p); err != nil && s.page.Load() == p {
					s.conn.Close()
				}
			}()
		},
		OnBeforeClose: s.BeforeClose,
		OnShutdown:    func(context.Context) { s.Close() },
	}
	if s.Windows != nil {
		opts.Windows = s.Windows
		opts.Windows.OnSuspend = func() { s.suspend(true) }
		opts.Windows.OnResume = func() { s.suspend(false) }
	}
	if webviewUserDataPath != "" && opts.Windows != nil {
		opts.Windows.WebviewUserDataPath = webviewUserDataPath
	}
	return opts
}

func (s *Shell) Startup(ctx context.Context) {
	s.ctx = ctx
	s.session = uihost.Attach(ctx, reloadHost{s.Host, s}, nil)
	for _, name := range []string{"reims:theme", "reims:ui-pong", "reims:ui-error"} {
		s.session.EventsOn(name, func(data ...any) {
			if name == "reims:ui-pong" {
				s.session.NoteAlive()
				if p := s.page.Load(); p != nil {
					select {
					case p.pong <- struct{}{}:
					default:
					}
				}
			}
			_ = s.conn.Call(ctx, protocol.FrontendEvent, protocol.Event{Name: name, Args: data}, nil)
		})
	}
	close(s.startup)
	if !s.CoreWatchdog {
		go s.session.Watch(ctx, s.watchdog())
	}
	go func() {
		<-s.conn.Closed()
		s.exit()
	}()
}

func (s *Shell) watchdog() uihost.Watchdog {
	return uihost.Watchdog{
		Hidden: s.hidden.Load,
		Ping:   func(ts int64) { s.Emit(s.ctx, "reims:ui-ping", ts) },
		Report: func(message string) { log.Print(message) },
	}
}

func (s *Shell) suspend(value bool) {
	select {
	case <-s.startup:
		s.session.SetSuspended(value)
		if !value && !s.CoreWatchdog {
			s.session.ScheduleProbe(s.watchdog(), "system resume", 2*time.Second)
		}
	default:
	}
}

func (s *Shell) event(ctx context.Context, name string, raw json.RawMessage) {
	select {
	case <-ctx.Done():
		return
	case <-s.startup:
	}
	if p := s.page.Load(); p == nil || !p.ready.Load() {
		return
	}
	var args []any
	if json.Unmarshal(raw, &args) != nil {
		s.conn.Close()
		return
	}
	if s.conn.NeedsResync() {
		s.Emit(s.ctx, protocol.StateChanged, true)
	}
	s.Emit(s.ctx, name, args...)
}

// Never make a synchronous RPC on the window-close thread. An exit ordered
// by Core, including EOF, is already authorized and must never ask again.
func (s *Shell) BeforeClose(ctx context.Context) bool {
	if s.exiting.Load() {
		return false
	}
	select {
	case <-s.conn.Closed():
		return false
	default:
	}
	if s.asked.CompareAndSwap(false, true) {
		go func() {
			defer s.asked.Store(false)
			var decision string
			if err := s.conn.Call(ctx, protocol.CloseRequested, nil, &decision); err == nil && (decision == protocol.QuitCore || decision == protocol.Detach) {
				s.exit()
			}
		}()
	}
	return true
}

func (s *Shell) exit() {
	if s.exiting.CompareAndSwap(false, true) {
		s.Host.Quit(s.ctx)
	}
}

func (s *Shell) Close() {
	s.once.Do(func() {
		s.exiting.Store(true)
		s.stop()
		s.conn.Close()
		select {
		case <-s.startup:
			s.session.DetachUI()
		default:
		}
	})
}
