package vmmdriver

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/linux/driverutil"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// Session tracks one supervised VMM and the guest port used by its endpoint.
type Session struct {
	client            *ControlClient
	GuestPort         int
	SessionGen        uint64
	ProcessCreateTime int64
	closeLog          func()
}

func (s *Session) Client() *ControlClient {
	if s == nil {
		return nil
	}
	return s.client
}
func (s *Session) Running() bool { return s.Client() != nil && !s.client.isDone() }

// SessionGenCounter generates monotonically increasing non-zero session
// generations prefixed with a random 40-bit process-instance epoch so restart
// cycles can never reuse an earlier generation.
type SessionGenCounter struct {
	mu    sync.Mutex
	epoch uint64
	seq   uint64
}

// Next returns the next unique non-zero session generation.
func (g *SessionGenCounter) Next() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.epoch == 0 {
		g.epoch = newSessionEpoch()
	}
	g.seq++
	if g.seq >= (1 << 24) {
		g.epoch = newSessionEpoch()
		g.seq = 1
	}
	return g.epoch | g.seq
}

// Sessions owns the live processes and the corresponding last-exit records.
type Sessions struct {
	mu       sync.Mutex
	gen      SessionGenCounter
	active   map[string]*Session
	lastExit map[string]ExitStatus
}

func newSessionEpoch() uint64 {
	var buf [8]byte
	var raw uint64
	if _, err := rand.Read(buf[:]); err == nil {
		raw = binary.LittleEndian.Uint64(buf[:])
	} else {
		raw = uint64(time.Now().UnixNano()) ^ (uint64(os.Getpid()) << 16)
	}
	prefix := raw & ((uint64(1) << 40) - 1)
	if prefix == 0 {
		prefix = 1
	}
	return prefix << 24
}

func (s *Sessions) Lookup(name string) (*Session, ExitStatus, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	s.mu.Lock()
	defer s.mu.Unlock()
	exit, ok := s.lastExit[key]
	return s.active[key], exit, ok
}

func (s *Sessions) ForgetExit(name string) {
	s.mu.Lock()
	delete(s.lastExit, strings.ToLower(name))
	s.mu.Unlock()
}

func (s *Sessions) HasActiveSessions() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.active {
		if sess.Running() {
			return true
		}
	}
	return false
}

func (s *Sessions) Close() {
	s.mu.Lock()
	active := s.active
	s.active = nil
	s.mu.Unlock()
	for _, sess := range active {
		if sess.client != nil {
			_ = sess.client.Kill()
			<-sess.client.Done()
		}
		sess.closeLog()
	}
}

// supervise publishes the process only after the ready handshake. An exit
// racing with startup must not leave a dead session in the inventory.
func (s *Sessions) supervise(ctx context.Context, name string, port int, proc Process, stderr io.Writer, log io.Closer, onExit func(string, ExitStatus)) error {
	key := strings.ToLower(name)
	sess := &Session{GuestPort: port}
	var closeOnce sync.Once
	closeLog := func() {
		if log != nil {
			closeOnce.Do(func() { _ = log.Close() })
		}
	}
	sess.closeLog = closeLog
	client, _, err := StartControlClient(ctx, proc, func(st ExitStatus) {
		s.mu.Lock()
		if s.active[key] == sess {
			delete(s.active, key)
		}
		if s.lastExit == nil {
			s.lastExit = make(map[string]ExitStatus)
		}
		s.lastExit[key] = st
		s.mu.Unlock()
		closeLog()
		if onExit != nil {
			onExit(name, st)
		}
	}, stderr)
	if err != nil {
		closeLog()
		return err
	}
	// Populate engine capabilities via bounded hello handshake before publishing.
	helloCtx, cancelHello := context.WithTimeout(ctx, time.Second)
	_, _ = client.Hello(helloCtx)
	cancelHello()

	s.mu.Lock()
	defer s.mu.Unlock()
	if !client.isDone() {
		if s.active == nil {
			s.active = make(map[string]*Session)
		}
		sess.client = client
		sess.SessionGen = s.gen.Next()
		if pid := client.PID(); pid > 0 {
			if ct, ok := host.ProcessCreateTime(uint32(pid)); ok {
				sess.ProcessCreateTime = ct
			}
		}
		s.active[key] = sess
		delete(s.lastExit, key)
	}
	return nil
}

// ResolveExecutable tries the explicit override, then a driver resolver, then
// the installed runtime. Only an injected launcher can run without a runtime.
func ResolveExecutable(path string, resolve func() (string, error), dataRoot func() string, launcher Launcher) (string, error) {
	if path = strings.TrimSpace(path); path != "" {
		return path, nil
	}
	if resolve != nil {
		p, err := resolve()
		if err != nil {
			return "", err
		}
		if p = strings.TrimSpace(p); p != "" {
			return p, nil
		}
	}
	root := dataRoot()
	if root != "" {
		inst, err := rt.ResolveForKind(&config.Config{DataRoot: root}, rt.ReimsVMMKind)
		if err == nil && inst != nil {
			if path := strings.TrimSpace(inst.ControlPath()); path != "" {
				return path, nil
			}
		}
	}
	if launcher != nil {
		return "reims-vmm.exe", nil
	}
	return "", fmt.Errorf("reims-vmm runtime is not installed (expected runtime kind %q)", rt.ReimsVMMKind)
}

// StartVM serializes lookup and launch with stop, delete and snapshot operations.
func StartVM[T any](name string, locks *driverutil.VMLocks, find func(string) (T, string, error), start func(T, string) error) (driver.StartResult, error) {
	unlock := locks.Lock(name)
	defer unlock()
	cfg, dir, err := find(name)
	if err != nil {
		return driver.StartResult{}, err
	}
	return driver.StartResult{}, start(cfg, dir)
}

func (s *Sessions) Launch(ctx context.Context, launcher Launcher, exe, dir string, cfg VMConfig, port int, stderr io.Writer, timeout time.Duration, onExit func(string, ExitStatus)) error {
	if launcher == nil {
		launcher = DefaultLauncher()
	}
	proc, err := launcher.Launch(ctx, exe, BuildBootArgs(cfg, filepath.Join(dir, serialLogFilename)))
	if err != nil {
		return fmt.Errorf("launch reims-vmm for %s: %w", cfg.Name, err)
	}
	sink, log := driverutil.OpenLog(filepath.Join(dir, vmmLogFilename), stderr)
	if timeout <= 0 {
		timeout = defaultReadyTimeout
	}
	readyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.supervise(readyCtx, cfg.Name, port, proc, sink, log, onExit)
}
