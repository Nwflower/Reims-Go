package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// FyRunClient is implemented by the native runtime's ConsoleClient. Keeping
// this interface here avoids introducing a host dependency on a macOS driver.
type FyRunClient interface {
	WithDialCheck(context.Context, func() error) context.Context
	PointerAvailable(context.Context) (bool, error)
	ScreenshotPNG(context.Context) ([]byte, error)
	HIDUsage(string) (uint16, error)
	SendKey(context.Context, uint16, bool) error
	SendPointer(context.Context, uint32, uint32, uint8, int32) error
}

// WithFyRun installs the client factory before the manager is shared.
// The factory receives the native endpoint without the transport prefix.
func (m *Manager) WithFyRun(factory func(string) FyRunClient) *Manager {
	m.fyRun = factory
	return m
}

func fyRunEndpoint(addr string) (string, bool) {
	endpoint := addr
	explicit := strings.HasPrefix(strings.ToLower(addr), "fyrun://")
	if explicit {
		endpoint = addr[len("fyrun://"):]
	}
	endpoint = strings.TrimPrefix(strings.TrimPrefix(endpoint, "pipe:"), "unix:")
	return endpoint, explicit || strings.HasPrefix(strings.ToLower(endpoint), `\\.\pipe\reims-fyrun-`) || filepath.Base(endpoint) == "fyrun.sock"
}

// A FyRun connection lasts one RPC. Input state lives across calls, including
// across the QMP cache lifetime, until Forget/Close or an instance change.
type fyRunState struct {
	client             FyRunClient
	endpoint, instance string
	identity           func() error
	held               map[uint16]bool
	x, y               uint32
	buttons            uint8
}

type fyRunSession struct {
	*fyRunState
	ctx    context.Context
	verify func() error
	closed bool
}

func fyRunConn(conn qmpSession) (*fyRunSession, bool) {
	if tracked, ok := conn.(*trackingSession); ok {
		conn = tracked.qmpSession
	}
	fy, ok := conn.(*fyRunSession)
	return fy, ok
}

func (m *Manager) runFyRun(key string, s *fyRunSession, b binding, operation func(qmpSession) error) (err error) {
	// Check out the state under the same VM locks as QMP. Concurrent Close
	// drains idle states only. An active operation drains its own on return.
	m.mu.Lock()
	old := m.inputs[key]
	delete(m.inputs, key)
	m.mu.Unlock()
	if old != nil && old.endpoint == s.endpoint && (b.instance == "" || old.instance == b.instance || old.instance == "") {
		old.client = s.client
		s.fyRunState = old
	} else {
		if old != nil {
			_ = old.releaseAll()
		}
		s.held = make(map[uint16]bool)
	}
	if b.instance != "" {
		s.instance = b.instance
	}
	if b.identity != nil {
		s.identity = b.identity
	} else if b.verify != nil {
		s.identity = func() error { return b.verify(context.Background()) }
	}
	if b.verify != nil {
		s.ctx = s.client.WithDialCheck(s.ctx, s.identity)
	}
	before, buttons := maps.Clone(s.held), s.buttons
	defer func() {
		if err == nil {
			err = s.ctx.Err()
		}
		// A successful standalone down intentionally spans calls. Batch
		// callbacks and interrupted gestures must not leave new inputs held.
		// Session.Release already owns cleanup if it closed this session.
		if !s.closed && (err != nil || s.ctx.Value(batchKey{}) != nil) {
			pending := maps.Clone(s.held)
			for usage := range before {
				delete(pending, usage)
			}
			if releaseErr := s.releaseHeld(pending, s.buttons&^buttons, s.ctx); releaseErr != nil {
				err = errors.Join(err, errors.New("release_unconfirmed"), releaseErr)
				if b.warn != nil {
					b.warn()
				}
			}
		}
		s.closed = true
		m.mu.Lock()
		closed := m.closed
		if !closed {
			if m.inputs == nil {
				m.inputs = make(map[string]*fyRunState)
			}
			m.inputs[key] = s.fyRunState
		}
		m.mu.Unlock()
		if closed {
			err = errors.Join(err, s.releaseAll())
		}
	}()
	return operation(&trackingSession{qmpSession: s, replayUnsafe: true})
}

func (s *fyRunState) releaseAll() error {
	return s.releaseHeld(s.held, s.buttons, context.Background())
}

func (s *fyRunState) releaseHeld(keys map[uint16]bool, buttons uint8, operation context.Context) error {
	if len(keys) == 0 && buttons == 0 {
		return nil
	}
	deadline := time.Now().Add(350 * time.Millisecond)
	if end, ok := operation.Value(batchDeadline{}).(time.Time); ok && end.Before(deadline) {
		deadline = end
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	recovery := s.recovery(ctx)
	var err error
	for _, usage := range slices.Sorted(maps.Keys(keys)) {
		err = errors.Join(err, recovery.key(usage, false))
	}
	if buttons != 0 {
		err = errors.Join(err, recovery.pointer(s.x, s.y, s.buttons&^buttons, 0))
	}
	return err
}

func (s *fyRunState) recovery(ctx context.Context) *fyRunSession {
	if s.identity != nil {
		ctx = s.client.WithDialCheck(ctx, s.identity)
	}
	return &fyRunSession{ctx: ctx, fyRunState: s, verify: s.identity}
}

func (s *fyRunSession) Close() error {
	s.closed = true
	return nil
}

func (s *fyRunSession) check() error {
	if s.closed {
		return errors.New("FyRun console session closed")
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.verify != nil {
		return s.verify()
	}
	return nil
}

func (s *fyRunSession) Query(command string, _ any) (json.RawMessage, error) {
	if command != "query-mice" {
		return nil, fmt.Errorf("unsupported FyRun query %q", command)
	}
	if err := s.check(); err != nil {
		return nil, err
	}
	active, err := s.client.PointerAvailable(s.ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal([]map[string]bool{{"current": active, "absolute": true}})
}

func (s *fyRunSession) Screendump(path string) (string, error) {
	if err := s.check(); err != nil {
		return "", err
	}
	data, err := s.client.ScreenshotPNG(s.ctx)
	if err != nil {
		return "", err
	}
	format := "png"
	// vmuse batches read geometry and crops from a binary P6 framebuffer.
	// Ordinary capture and app windows can consume the native PNG directly.
	if s.ctx.Value(batchKey{}) != nil {
		format = "ppm"
		data, err = framePPM(s.ctx, data)
		if err != nil {
			return "", err
		}
	}
	if err := s.ctx.Err(); err != nil {
		return "", err
	}
	return format, os.WriteFile(path, data, 0600)
}

func framePPM(ctx context.Context, data []byte) ([]byte, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width*cfg.Height > 64<<20 {
		return nil, errors.New("FyRun frame too large")
	}
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	header := fmt.Sprintf("P6\n%d %d\n255\n", cfg.Width, cfg.Height)
	out := make([]byte, len(header)+3*cfg.Width*cfg.Height)
	i := copy(out, header)
	row := image.NewNRGBA(image.Rect(0, 0, cfg.Width, 1))
	for y := range cfg.Height {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		draw.Draw(row, row.Rect, src, image.Pt(0, y), draw.Src)
		for x := range cfg.Width {
			i += copy(out[i:i+3], row.Pix[x*4:x*4+3])
		}
	}
	return out, nil
}
