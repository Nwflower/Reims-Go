// Package desktopcore owns the Windows application lifetime and ephemeral views.
package desktopcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/corehost"
	"github.com/Nwflower/reims-go/internal/corehost/protocol"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/uishell"
)

const closeTimeout = 2 * time.Second

type manager struct {
	ctx            context.Context
	quit           context.CancelFunc
	app            *app.App
	hooks          app.Lifecycle
	prepareWebview func() string
	bridge         corehost.Bridge
	session        atomic.Pointer[uihost.Session]

	// Only launchers take this lock. Neither RPCs nor the reaper need it.
	mu              sync.Mutex
	current         *generation
	webviewPrepared bool
	webviewPath     string
}

type generation struct {
	session  *uihost.Session
	job      *prociso.RuntimeJob
	child    *prociso.StdioManagedProcess
	conn     *coreipc.Conn
	attached chan struct{}
	exited   chan struct{}
	closing  chan struct{}
	done     chan struct{}
}

func newManager(parent context.Context, a *app.App, h app.Lifecycle, prepareWebview func() string) *manager {
	ctx, quit := context.WithCancel(parent)
	m := &manager{ctx: ctx, quit: quit, app: a, hooks: h, prepareWebview: prepareWebview}
	h.Core.Quit = quit
	h.Core.OnSuspend, h.Core.OnResume = h.OnSuspend, h.OnResume
	h.Core.AcquireVMMutation = config.AcquireVMMutation
	h.Core.Events = &m.bridge.RemoteUIHost
	h.Core.EnsureUI = m.EnsureUI
	return m
}

func (m *manager) Close() {
	m.quit()
	m.mu.Lock()
	defer m.mu.Unlock()
	if g := m.current; g != nil {
		<-g.done
		m.current = nil
	}
}

func (m *manager) attached() bool {
	return m.session.Load().IsAlive()
}

// EnsureUI returns only after the App session is installed. Callers can
// immediately send a tray command, even before the first renderer handshake.
func (m *manager) EnsureUI() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if g := m.current; g != nil {
		select {
		case <-g.closing:
		case <-g.exited:
		case <-g.conn.Closed():
		default:
			return m.ctx.Err()
		}
		<-g.done
		m.current = nil
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	if !m.webviewPrepared && m.prepareWebview != nil {
		m.webviewPath = m.prepareWebview()
		m.webviewPrepared = true
	}
	if err := m.ctx.Err(); err != nil {
		return err
	}
	g, err := m.launch()
	if err != nil {
		return fmt.Errorf("start desktop UI: %w", err)
	}
	m.current = g
	go m.reap(g)
	return nil
}

func (m *manager) launch() (*generation, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	id, err := processid.Current()
	if err != nil {
		return nil, err
	}
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		return nil, err
	}
	g := &generation{job: job, attached: make(chan struct{}), exited: make(chan struct{}), closing: make(chan struct{}), done: make(chan struct{})}
	c := uishell.Credentials{
		Core:                coreipc.Peer{PID: int(id.PID), CreateTime100ns: id.CreateTime100ns},
		WebviewUserDataPath: m.webviewPath,
	}
	c.Token.Generate()
	c.AssetToken.Generate()
	m.bridge.AssetToken = c.AssetToken
	m.bridge.AttachUI = func(h uihost.UIHost) {
		g.session = m.hooks.AttachUI(h)
	}
	m.bridge.OnAttached = func() {
		m.session.Store(g.session)
		close(g.attached)
	}
	m.bridge.OnClosing = func(decision string) {
		if decision == protocol.QuitCore {
			m.quit()
		}
		close(g.closing)
	}

	// The child starts suspended and is put in a fresh kill-on-close Job
	// before it can read credentials or spawn any WebView2 subprocesses.
	g.child, err = prociso.SpawnInRuntimeJobWithStdio(job, exe, []string{UIArg}, "", nil)
	if err != nil {
		job.Close()
		return nil, err
	}
	go io.Copy(io.Discard, g.child.Stdout())
	go io.Copy(os.Stderr, g.child.Stderr())
	go func() {
		_, _ = g.child.Wait()
		close(g.exited)
	}()
	if err = m.connect(g, c); err != nil {
		job.Close()
		<-g.exited
		if g.conn != nil {
			g.conn.Close()
			g.conn.Wait()
			m.bridge.DetachUI()
		}
		g.closePipes()
		return nil, err
	}
	return g, nil
}

func (m *manager) connect(g *generation, c uishell.Credentials) error {
	in := g.child.Stdin()
	defer in.Close()
	peer := coreipc.Peer{PID: g.child.PID(), CreateTime100ns: g.child.CreateTime100ns()}
	if peer.CreateTime100ns <= 0 {
		return coreipc.ErrAuth
	}
	hooks := m.hooks
	before := hooks.OnBeforeClose
	hooks.OnBeforeClose = func(ctx context.Context) bool {
		return before(uihost.WithCloseSession(ctx, g.session))
	}
	listener, err := m.bridge.Listen(c.Token, peer, m.app, hooks)
	if err != nil {
		return err
	}
	defer listener.Close()
	c.Endpoint = listener.Endpoint()
	if err = json.NewEncoder(in).Encode(c); err != nil {
		return err
	}
	if err = in.Close(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(m.ctx, 15*time.Second)
	defer cancel()
	go func() {
		select {
		case <-g.exited:
			cancel()
		case <-ctx.Done():
		}
	}()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	g.conn, err = listener.Accept()
	if err != nil {
		return err
	}
	select {
	case <-g.attached:
		return nil
	case <-g.conn.Closed():
		return coreipc.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *generation) closePipes() {
	g.child.Stdout().Close()
	g.child.Stderr().Close()
}

func (m *manager) reap(g *generation) {
	defer close(g.done)
	select {
	case <-g.closing:
	case <-m.ctx.Done():
	case <-g.conn.Closed():
	case <-g.exited:
	}
	m.hooks.DetachUI()
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	decision := protocol.Detach
	if m.ctx.Err() != nil {
		decision = protocol.QuitCore
	}
	_ = g.conn.Call(ctx, "ui/Quit", decision, nil)
	select {
	case <-g.exited:
	case <-ctx.Done():
	}
	g.job.Close()
	<-g.exited
	g.closePipes()
	g.conn.Close()
	m.bridge.DetachUI()
}
