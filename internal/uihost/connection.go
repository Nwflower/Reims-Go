package uihost

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

type closeSessionKey struct{}

// WithCloseSession pins the window that originated a remote close request.
func WithCloseSession(ctx context.Context, s *Session) context.Context {
	return context.WithValue(ctx, closeSessionKey{}, s)
}

func (c *Connection) CloseSession(ctx context.Context) *Session {
	if s, ok := ctx.Value(closeSessionKey{}).(*Session); ok {
		return s
	}
	return c.Current()
}

// Connection serializes replacement without holding the publication lock
// across callbacks. Detach drains the old session before the next is visible.
type Connection struct {
	mu      sync.RWMutex
	current *Session
}

func (c *Connection) Current() *Session {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.current
}

func (c *Connection) Replace(ctx context.Context, host UIHost, onDisconnect func()) {
	// Only replacement waits for the drain. On and off callbacks can
	// synchronously call DetachUI, including while this goroutine runs off.
	for {
		old := c.Current()
		if old != nil {
			old.DetachUI()
			old.drain.Wait()
		}
		c.mu.Lock()
		if c.current == old {
			break
		}
		c.mu.Unlock() // Another replacement won. Drain its session first.
	}
	var session *Session
	session = Attach(ctx, host, func() {
		current := c.Current() // Wait for publication even for an already canceled parent.
		if current == session && onDisconnect != nil {
			onDisconnect()
		}
	})
	c.current = session
	c.mu.Unlock()
}

func (c *Connection) DetachUI() {
	c.Current().DetachUI()
}

// Commit serializes a short state change with invalidation. Callers must not
// wait for user input or invoke arbitrary UI callbacks under this lock.
// Generation zero is reserved for in-process hooks with no UI ever attached.
func (c *Connection) Commit(gen uint64, apply func()) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := c.current
	if s.Generation() != gen {
		return ErrDetached
	}
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.IsAlive() {
			return ErrDetached
		}
	}
	if apply != nil {
		apply()
	}
	return nil
}

// PromptID keeps the session generation in the opaque ID echoed by the UI.
// Callers also look up the complete ID in their pending map before delivery.
func (s *Session) PromptID(kind string, seq uint64) string {
	id := fmt.Sprintf("%s-%d", kind, seq)
	if s == nil {
		return id
	}
	return id + "@" + strconv.FormatUint(s.gen, 10)
}

func (c *Connection) Reply(id string, deliver func()) error {
	_, suffix, ok := strings.Cut(id, "@")
	if !ok {
		return c.Commit(0, deliver)
	}
	gen, err := strconv.ParseUint(suffix, 10, 64)
	if err != nil || gen == 0 {
		return ErrDetached
	}
	return c.Commit(gen, deliver)
}
