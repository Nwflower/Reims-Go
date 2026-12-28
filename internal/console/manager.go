// Package console serializes host-owned QMP console operations per VM.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/syncutil"
)

const (
	vmLifecycleLockFile = ".reims-go-vm-operation.lock"
	// defaultIdleTimeout releases a cached QMP session promptly once console
	// activity pauses.
	defaultIdleTimeout = 2000 * time.Millisecond
	// defaultMaxLifetime caps how long one cached QMP session may stay open
	// even under continuous polling (such as 125ms appwindow capture). Bounding
	// total lifetime well below qmp.Dial's 5-second greeting timeout ensures
	// external QMP clients (reims-ctl, qmp-blockstats) queued behind QEMU's
	// single-client socket are accepted before timing out.
	defaultMaxLifetime = 3000 * time.Millisecond
)

// Manager arbitrates screen and input operations so concurrent host features
// never open competing QMP clients for the same VM. Finished sessions stay
// cached briefly per VM so frequent polling reuses one QMP connection.
type Manager struct {
	locks       syncutil.KeyedMutex
	dial        func(context.Context, string) (qmpSession, error)
	idleTimeout time.Duration
	maxLifetime time.Duration

	mu       sync.Mutex
	closed   bool
	nextGen  uint64
	sessions map[string]*idleSession
}

type idleSession struct {
	conn      qmpSession
	createdAt time.Time
	timer     *time.Timer
	gen       uint64
}

type lockScopeKey struct{}

type releaseAfterUseKey struct{}

// ReleaseAfterUse lets an infrequent operation use the console's usual locks,
// retry policy and any open connection, then release QEMU's single client slot.
func ReleaseAfterUse(ctx context.Context) context.Context {
	if ctx == nil {
		// Preserve the manager's normal "console context is unavailable" error.
		return nil
	}
	return context.WithValue(ctx, releaseAfterUseKey{}, true)
}

type lockScope struct {
	manager *Manager
	key     string
	active  atomic.Bool
}

type qmpSession interface {
	Execute(command string, args any) error
	Query(command string, args any) (json.RawMessage, error)
	Screendump(string) (string, error)
	Close() error
}

func NewManager() *Manager { return &Manager{} }

// NewManagerWithResolver consults the active runtime only on a fresh dial.
func NewManagerWithResolver(resolve func(context.Context, string) string) *Manager {
	return &Manager{dial: func(ctx context.Context, dir string) (qmpSession, error) {
		return qmp.Dial(ctx, "unix", resolve(ctx, dir))
	}}
}

// WithVM serializes a lifecycle operation with computer-use requests for the
// same VM. Nested operations inherit the lock scope through their context.
func (m *Manager) WithVM(ctx context.Context, vmDir string, operation func(context.Context) error) error {
	return m.withVM(ctx, vmDir, operation)
}

// Forget releases any cached idle QMP session for the VM. It respects the
// active WithVM lock scope, so lifecycle hooks may call it from inside a VM
// operation without deadlocking.
func (m *Manager) Forget(ctx context.Context, vmDir string) error {
	key, err := lockKey(vmDir)
	if err != nil {
		return err
	}
	release, err := m.acquire(ctx, vmDir)
	if err != nil {
		return err
	}
	defer release()
	m.evictSession(key)
	return nil
}

// Close releases every cached idle QMP session and prevents further caching.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	drained := make([]qmpSession, 0, len(m.sessions))
	for key, session := range m.sessions {
		if session.timer != nil {
			session.timer.Stop()
		}
		if session.conn != nil {
			drained = append(drained, session.conn)
		}
		delete(m.sessions, key)
	}
	m.mu.Unlock()
	for _, conn := range drained {
		_ = conn.Close()
	}
}

func (m *Manager) idleDuration() time.Duration {
	if m.idleTimeout > 0 {
		return m.idleTimeout
	}
	return defaultIdleTimeout
}

func (m *Manager) maxLifetimeDuration() time.Duration {
	if m.maxLifetime > 0 {
		return m.maxLifetime
	}
	return defaultMaxLifetime
}

func (m *Manager) takeSession(key string) (qmpSession, time.Time) {
	m.mu.Lock()
	session, ok := m.sessions[key]
	if !ok {
		m.mu.Unlock()
		return nil, time.Time{}
	}
	delete(m.sessions, key)
	if session.timer != nil {
		session.timer.Stop()
	}
	m.mu.Unlock()
	if time.Since(session.createdAt) >= m.maxLifetimeDuration() {
		_ = session.conn.Close()
		return nil, time.Time{}
	}
	return session.conn, session.createdAt
}

func (m *Manager) putSession(key string, conn qmpSession, createdAt time.Time) {
	if conn == nil {
		return
	}
	remaining := m.maxLifetimeDuration() - time.Since(createdAt)
	if remaining <= 0 {
		_ = conn.Close()
		return
	}
	timeout := m.idleDuration()
	if remaining < timeout {
		timeout = remaining
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = conn.Close()
		return
	}
	if m.sessions == nil {
		m.sessions = make(map[string]*idleSession)
	}
	var replaced qmpSession
	if existing, ok := m.sessions[key]; ok {
		if existing.timer != nil {
			existing.timer.Stop()
		}
		replaced = existing.conn
	}
	m.nextGen++
	gen := m.nextGen
	m.sessions[key] = &idleSession{
		conn:      conn,
		createdAt: createdAt,
		gen:       gen,
		timer: time.AfterFunc(timeout, func() {
			m.expireSession(key, gen)
		}),
	}
	m.mu.Unlock()
	if replaced != nil {
		_ = replaced.Close()
	}
}

func (m *Manager) expireSession(key string, gen uint64) {
	m.mu.Lock()
	session, ok := m.sessions[key]
	if !ok || session.gen != gen {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, key)
	m.mu.Unlock()
	_ = session.conn.Close()
}

func (m *Manager) evictSession(key string) {
	if conn, _ := m.takeSession(key); conn != nil {
		_ = conn.Close()
	}
}

// Screendump writes one PPM frame while holding the VM's console lock.
func (m *Manager) Screendump(ctx context.Context, vmDir, path string) (string, error) {
	var format string
	err := m.withConn(ctx, vmDir, func(conn qmpSession) error {
		var err error
		format, err = conn.Screendump(path)
		return err
	})
	return format, err
}

// ScreendumpDisplay selects a specific guest display under the same console lock.
func (m *Manager) ScreendumpDisplay(ctx context.Context, vmDir, path, device string, head int) (string, error) {
	var format string
	err := m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		var err error
		format, err = qmp.ScreendumpDisplay(conn, path, device, head)
		return err
	})
	return format, err
}

// TypeText sends US-layout key strokes as one serialized console job.
func (m *Manager) TypeText(ctx context.Context, vmDir, text string, progress func(done, total int)) (int, error) {
	strokes, err := qmp.Strokes(text)
	if err != nil {
		return 0, err
	}
	if len(strokes) == 0 {
		return 0, errors.New("nothing to type")
	}
	done := 0
	err = m.withConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.TypeStrokes(ctx, conn, strokes, 20*time.Millisecond, 15*time.Millisecond, func(n int) {
			done = n
			if progress != nil {
				progress(n, len(strokes))
			}
		})
	})
	return done, err
}

// SendAbsoluteClickAndPaste clicks at normalized coordinates and presses Command+V
// while holding the VM's exclusive console lock.
func (m *Manager) SendAbsoluteClickAndPaste(ctx context.Context, vmDir string, normX, normY float64, activateClick bool, commandKey string, focusWait time.Duration) error {
	if focusWait <= 0 {
		focusWait = 120 * time.Millisecond
	}
	return m.withConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.ClickAndPaste(ctx, conn, normX, normY, activateClick, 550*time.Millisecond, 25*time.Millisecond, focusWait, 25*time.Millisecond, commandKey)
	})
}

// SendPasteShortcut sends Command+V through the same exclusive console path.
func (m *Manager) SendPasteShortcut(ctx context.Context, vmDir string) error {
	return m.SendPasteShortcutCombo(ctx, vmDir, "")
}

// SendPasteShortcutCombo presses a guest's paste combination (such as
// "ctrl+shift+v") through the exclusive console path; an empty combo means
// the macOS default.
func (m *Manager) SendPasteShortcutCombo(ctx context.Context, vmDir, combo string) error {
	if strings.TrimSpace(combo) == "" {
		combo = qmp.DefaultPasteCombo
	}
	key, modifiers, err := qmp.ParseKeyCombo(combo)
	if err != nil {
		return err
	}
	return m.withConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.PressCombo(ctx, conn, 25*time.Millisecond, key, modifiers...)
	})
}

func (m *Manager) PointerAvailable(ctx context.Context, vmDir string) (bool, error) {
	var available bool
	err := m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		mice, err := qmp.QueryMice(conn)
		if err == nil {
			available = qmp.HasCurrentAbsoluteMouse(mice)
		}
		return err
	})
	return available, err
}

func (m *Manager) MouseMove(ctx context.Context, vmDir string, x, y, width, height int) error {
	return m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.MouseMove(conn, x, y, width, height)
	})
}

func (m *Manager) MouseButton(ctx context.Context, vmDir, button string, down bool) error {
	return m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.MouseButton(conn, button, down)
	})
}

func (m *Manager) MouseButtonAt(ctx context.Context, vmDir string, x, y, width, height int, button string, down bool) error {
	return m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.MouseButtonAt(conn, x, y, width, height, button, down)
	})
}

func (m *Manager) SendKey(ctx context.Context, vmDir, key string, down bool) error {
	return m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.SendKey(conn, key, down)
	})
}

func (m *Manager) ReleaseInputs(ctx context.Context, vmDir string, keys, buttons []string) error {
	return m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.ReleaseInputs(conn, keys, buttons)
	})
}

func (m *Manager) MouseClick(ctx context.Context, vmDir, button string) error {
	return m.withConn(ctx, vmDir, func(conn qmpSession) error {
		if err := qmp.MouseButton(conn, button, true); err != nil {
			return err
		}
		released := false
		defer func() {
			if !released {
				_ = qmp.MouseButton(conn, button, false)
			}
		}()
		timer := time.NewTimer(50 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if err := qmp.MouseButton(conn, button, false); err != nil {
			return err
		}
		released = true
		return nil
	})
}

func (m *Manager) MouseScroll(ctx context.Context, vmDir string, delta int, horizontal bool) error {
	return m.withCancelableConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.MouseScroll(ctx, conn, delta, horizontal)
	})
}

func (m *Manager) PressKey(ctx context.Context, vmDir, key string, modifiers ...string) error {
	key, err := normalizeKeyCode(key)
	if err != nil {
		return err
	}
	normalizedModifiers := make([]string, len(modifiers))
	for i, modifier := range modifiers {
		normalizedModifiers[i], err = normalizeModifier(modifier)
		if err != nil {
			return err
		}
	}
	return m.withConn(ctx, vmDir, func(conn qmpSession) error {
		return qmp.PressCombo(ctx, conn, 25*time.Millisecond, key, normalizedModifiers...)
	})
}

func normalizeKeyCode(key string) (string, error) {
	if key == " " {
		return "spc", nil
	}
	code := strings.ToLower(strings.TrimSpace(key))
	switch code {
	case "space":
		code = "spc"
	case "escape":
		code = "esc"
	case "enter", "return":
		code = "ret"
	case "pageup":
		code = "page_up"
	case "pagedown":
		code = "page_down"
	}
	if code == "" {
		return "", errors.New("key is required")
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return "", fmt.Errorf("unsupported key code %q", key)
		}
	}
	return code, nil
}

// NormalizeHeldKey maps a key or modifier name to the QMP key code that
// SendKey and ReleaseInputs take, so a caller can hold Command as well as A.
func NormalizeHeldKey(key string) (string, error) {
	if code, err := normalizeModifier(key); err == nil {
		return code, nil
	}
	return normalizeKeyCode(key)
}

func normalizeModifier(modifier string) (string, error) {
	code := strings.ToLower(strings.TrimSpace(modifier))
	switch code {
	case "cmd", "command", "meta", "super":
		code = "meta_l"
	case "shift_l":
		code = "shift"
	case "ctrl", "ctrl_l", "control":
		code = "ctrl"
	case "alt_l", "option", "option_l":
		code = "alt"
	case "option_r":
		code = "alt_r"
	}
	switch code {
	case "shift", "shift_r", "ctrl", "ctrl_r", "alt", "alt_r", "meta_l", "meta_r":
		return code, nil
	default:
		return "", fmt.Errorf("unsupported key modifier %q", modifier)
	}
}

func (m *Manager) withConn(ctx context.Context, vmDir string, operation func(qmpSession) error) error {
	return m.withConnMode(ctx, vmDir, false, operation)
}

// Operations that never hold keys or buttons across commands can close
// their connection on cancellation. Others need it for cleanup.
func (m *Manager) withCancelableConn(ctx context.Context, vmDir string, operation func(qmpSession) error) error {
	return m.withConnMode(ctx, vmDir, true, operation)
}

func (m *Manager) withConnMode(ctx context.Context, vmDir string, cancelIO bool, operation func(qmpSession) error) error {
	if operation == nil {
		return errors.New("console operation is unavailable")
	}
	if ctx == nil {
		return errors.New("console context is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := lockKey(vmDir)
	if err != nil {
		return err
	}
	nested := m.hasLockScope(ctx, key)
	releaseAfterUse, _ := ctx.Value(releaseAfterUseKey{}).(bool)
	release, err := m.acquire(ctx, vmDir)
	if err != nil {
		return err
	}
	defer release()
	if !nested {
		unlockFile, err := filelock.Acquire(ctx, filepath.Join(vmDir, vmLifecycleLockFile), 25*time.Millisecond)
		if err != nil {
			return err
		}
		defer unlockFile()
	}
	// QEMU serves one QMP client at a time. Both locks stay held through the
	// operation and release when it returns; an idle cached session holds no
	// lock and is closed on expiry or before any VM lifecycle operation.
	dial := m.dial
	if dial == nil {
		dial = func(ctx context.Context, vmDir string) (qmpSession, error) {
			return qmp.Dial(ctx, "unix", (qmp.SocketLocation{Directory: vmDir}).Resolve())
		}
	}
	if !nested {
		if cached, createdAt := m.takeSession(key); cached != nil {
			tracked, keep, err := runSession(ctx, cached, cancelIO, !releaseAfterUse, operation)
			if err == nil {
				if keep {
					m.putSession(key, cached, createdAt)
				}
				return nil
			}
			if tracked.replayUnsafe || ctx.Err() != nil || !isReconnectableErr(err) {
				return err
			}
			// Redial once for a failed read-only operation or an unsent input.
		}
	}
	conn, err := dial(ctx, vmDir)
	if err != nil {
		return err
	}
	createdAt := time.Now()
	_, keep, err := runSession(ctx, conn, cancelIO, !nested && !releaseAfterUse, operation)
	if keep {
		m.putSession(key, conn, createdAt)
	}
	return err
}

// trackingSession protects the entire operation, including multi-command
// gestures. Losing the first reply does not mean the input was not delivered.
type trackingSession struct {
	qmpSession
	replayUnsafe bool
}

func (t *trackingSession) Execute(command string, args any) error {
	err := t.qmpSession.Execute(command, args)
	t.record(command, err)
	return err
}

func (t *trackingSession) Query(command string, args any) (json.RawMessage, error) {
	data, err := t.qmpSession.Query(command, args)
	t.record(command, err)
	return data, err
}

func (t *trackingSession) Screendump(path string) (string, error) {
	format, err := t.qmpSession.Screendump(path)
	t.record("screendump", err)
	return format, err
}

func (t *trackingSession) record(command string, err error) {
	if err == nil {
		t.replayUnsafe = true
		return
	}
	if command == "screendump" || command == "query-mice" {
		return
	}
	// QMP's zero-byte write marker is private. Only retry a write to an
	// already locally closed socket. A read failure or an ambiguous write
	// failure must never replay a key stroke, click or paste.
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "write" || !errors.Is(op, net.ErrClosed) {
		t.replayUnsafe = true
	}
}

// runSession runs operation on conn and reports whether conn is still healthy
// enough to cache when cacheable is true.
func runSession(ctx context.Context, conn qmpSession, cancelIO, cacheable bool, operation func(qmpSession) error) (tracked *trackingSession, keep bool, err error) {
	tracked = &trackingSession{qmpSession: conn}
	var canceled atomic.Bool
	closeConn := sync.OnceFunc(func() { _ = conn.Close() })
	var cancelDone chan struct{}
	var stopCancel func() bool
	if cancelIO {
		cancelDone = make(chan struct{})
		stopCancel = context.AfterFunc(ctx, func() {
			canceled.Store(true)
			closeConn()
			close(cancelDone)
		})
	}
	completed := false
	defer func() {
		if cancelIO && !stopCancel() {
			<-cancelDone
		}
		keep = completed && cacheable && err == nil && !canceled.Load() && ctx.Err() == nil
		if !keep {
			closeConn()
		}
	}()
	err = operation(tracked)
	completed = true
	return tracked, false, err
}

func isReconnectableErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	if qmp.IsTransportError(err) {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}

func (m *Manager) withVM(ctx context.Context, vmDir string, operation func(context.Context) error) error {
	if operation == nil {
		return errors.New("console operation is unavailable")
	}
	key, err := lockKey(vmDir)
	if err != nil {
		return err
	}
	if m.hasLockScope(ctx, key) {
		m.evictSession(key)
		return operation(ctx)
	}
	release, err := m.acquire(ctx, vmDir)
	if err != nil {
		return err
	}
	defer release()
	m.evictSession(key)
	scope := &lockScope{manager: m, key: key}
	scope.active.Store(true)
	defer scope.active.Store(false)
	return operation(context.WithValue(ctx, lockScopeKey{}, scope))
}

func (m *Manager) acquire(ctx context.Context, vmDir string) (func(), error) {
	if m == nil {
		return nil, errors.New("console manager is unavailable")
	}
	if ctx == nil {
		return nil, errors.New("console context is unavailable")
	}
	key, err := lockKey(vmDir)
	if err != nil {
		return nil, err
	}
	if m.hasLockScope(ctx, key) {
		return func() {}, nil
	}
	return m.locks.Acquire(ctx, key)
}

func (m *Manager) hasLockScope(ctx context.Context, key string) bool {
	if ctx == nil {
		return false
	}
	scope, ok := ctx.Value(lockScopeKey{}).(*lockScope)
	return ok && scope.manager == m && scope.key == key && scope.active.Load()
}

func lockKey(vmDir string) (string, error) {
	if strings.TrimSpace(vmDir) == "" {
		return "", errors.New("VM directory is unavailable")
	}
	abs, err := filepath.Abs(vmDir)
	if err != nil {
		return "", fmt.Errorf("resolve VM directory: %w", err)
	}
	key := filepath.Clean(abs)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key, nil
}
