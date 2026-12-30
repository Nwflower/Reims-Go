package vmuse

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"maps"
	"slices"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/thumb"
	p "github.com/Nwflower/reims-go/pkg/pluginproto"
)

type Session interface {
	qmp.Executor
	Context() context.Context
	Screendump(string) (string, error)
	PointerAvailable() error
	Release(context.Context, []string, []string, func() error) error
}

var ErrEnded = errors.New("original VM process ended")

type Guard struct {
	Instance     string
	Charge       func() error
	FirstCharged bool // Host admission paid for the first step before creating the session.
	Verify       func(context.Context) error
	// Identity is independent of plugin permissions. Only confirmed process
	// exit or PID reuse may report ErrEnded.
	Identity func() error
	Warn     func()
}

type execution struct {
	Session
	Guard
	path            string
	size            image.Point
	keys, buttons   map[string]bool
	result          p.ConsoleBatchResult
	remaining       int
	cleanupDeadline time.Time
}

func (plan Plan) Run(session Session, dir string, guard Guard) (out p.ConsoleBatchResult, err error) {
	e := execution{Session: session, Guard: guard, remaining: MaxImageBytes - (16 << 10), keys: map[string]bool{}, buttons: map[string]bool{}}
	if end, ok := session.Context().Deadline(); ok {
		e.cleanupDeadline = end.Add(200 * time.Millisecond)
	}
	e.result = p.ConsoleBatchResult{OperationID: rand.Text(), ReleaseState: p.Released}
	defer func() {
		e.cleanup()
		if err == nil {
			err = checkBatchSize(e.result)
		}
		if err != nil {
			e.result.Error = BatchFailure(err, e.result.ReleaseState)
			// Never publish pixels after an unsuccessful delivery check.
			e.result.Frames = nil
		}
		out = e.result
	}()
	path, remove, err := NewCapture(dir)
	if err != nil {
		return
	}
	e.path = path
	defer func() { remove(err != nil || session.Context().Err() != nil) }()
	for i, s := range plan.steps {
		before := func(size image.Point) error {
			if i == 0 {
				if err := plan.checkBounds(size); err != nil {
					return err
				}
			}
			if e.size != (image.Point{}) && size != e.size {
				return errors.New("display changed")
			}
			if err := e.verify(); err != nil {
				return err
			}
			if guard.Charge != nil && (i != 0 || !guard.FirstCharged) {
				return guard.Charge()
			}
			return nil
		}
		if s.Action == "capture" {
			err = e.capture(s, before)
		} else if err = e.check(); err == nil {
			if err = before(e.size); err == nil {
				err = e.step(s)
			}
		}
		if err != nil {
			return
		}
		e.result.Executed++
	}
	err = e.check()
	return
}

func (e *execution) verify() error {
	ctx := e.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.Verify(ctx); err != nil {
		return err
	}
	if err := e.Identity(); err != nil {
		return err
	}
	return ctx.Err()
}

// Standard QMP exposes the actual primary framebuffer geometry in the
// screendump header. Never substitute configured resolution or window size.
// A capture consumes this same dump, while input-only probes expose no pixels.
func (e *execution) dump() error {
	if err := e.verify(); err != nil {
		return err
	}
	format, err := e.Screendump(e.path)
	if err != nil {
		return err
	}
	if format != "ppm" {
		return errors.New("expected QMP PPM frame")
	}
	return nil
}

func (e *execution) check() error {
	if err := e.dump(); err != nil {
		return err
	}
	size, err := thumb.Size(e.path, "ppm")
	if err != nil {
		return err
	}
	observeDisplay(e.Context(), size)
	if e.size != (image.Point{}) && e.size != size {
		return errors.New("display changed")
	}
	e.size = size
	return e.verify()
}

func (e *execution) wait(ms int) error {
	select {
	case <-e.Context().Done():
		return e.Context().Err()
	case <-time.After(time.Duration(ms) * time.Millisecond):
		return e.check()
	}
}

func (e *execution) button(at image.Point, name string, down bool) error {
	if err := e.verify(); err != nil {
		return err
	}
	if down {
		e.buttons[name] = true
	}
	err := qmp.MouseButtonAt(e.Session, at.X, at.Y, e.size.X, e.size.Y, name, down)
	if err == nil && !down {
		delete(e.buttons, name)
	}
	return err
}

func (e *execution) key(s p.ConsoleStep, down bool) error {
	codes := keyCodes(s)
	if !down {
		slices.Reverse(codes)
	}
	for _, code := range codes {
		if err := e.verify(); err != nil {
			return err
		}
		if down {
			e.keys[code] = true
		}
		if err := qmp.SendKey(e.Session, code, down); err != nil {
			return err
		}
		if !down {
			delete(e.keys, code)
		}
	}
	return nil
}

func (e *execution) capture(s p.ConsoleStep, before func(image.Point) error) error {
	if err := e.dump(); err != nil {
		return err
	}
	shot, err := Screenshot(e.Context(), captureParams(s), e.path, "ppm", s.Format, 0, e.Instance, e.remaining, before)
	if err != nil {
		return err
	}
	size := image.Pt(shot.SourceWidth, shot.SourceHeight)
	if e.size != (image.Point{}) && size != e.size {
		return errors.New("display changed")
	}
	e.size = size
	e.remaining -= len(shot.Data)
	e.result.Frames = append(e.result.Frames, shot)
	return e.verify()
}

func (e *execution) step(s p.ConsoleStep) error {
	switch s.Action {
	case "wait":
		return e.wait(s.DurationMS)
	case "scroll":
		unit := 1
		if s.Delta < 0 {
			unit = -1
		}
		for i := 0; i != s.Delta; i += unit {
			if i != 0 {
				if err := e.wait(15); err != nil {
					return err
				}
			}
			if err := qmp.MouseScroll(e.Context(), e.Session, unit, s.Horizontal); err != nil {
				return err
			}
		}
		return nil
	case "key_down", "key_up":
		return e.key(s, s.Action == "key_down")
	case "key":
		if err := e.key(s, true); err != nil {
			return err
		}
		if err := e.wait(s.DurationMS); err != nil {
			return err
		}
		return e.key(s, false)
	}
	if err := e.PointerAvailable(); err != nil {
		return err
	}
	if err := e.verify(); err != nil {
		return err
	}
	at, _ := point(s, s.X, s.Y, e.size)
	switch s.Action {
	case "mouse_move":
		return qmp.MouseMove(e.Session, at.X, at.Y, e.size.X, e.size.Y)
	case "mouse_down", "mouse_up":
		return e.button(at, s.Button, s.Action == "mouse_down")
	}
	count := 1
	if s.Action == "double_click" {
		count = 2
	}
	for i := range count {
		if i > 0 {
			if err := e.wait(80); err != nil {
				return err
			}
		}
		if err := e.button(at, s.Button, true); err != nil {
			return err
		}
		if err := e.wait(s.DurationMS); err != nil {
			return err
		}
		if s.Action == "drag" {
			at, _ = point(s, s.ToX, s.ToY, e.size)
			if err := qmp.MouseMove(e.Session, at.X, at.Y, e.size.X, e.size.Y); err != nil {
				return err
			}
		}
		if err := e.button(at, s.Button, false); err != nil {
			return err
		}
	}
	return nil
}

func (e *execution) cleanup() {
	if len(e.keys)+len(e.buttons) == 0 {
		return
	}
	e.result.ReleaseState = p.ReleaseUnconfirmed
	keys, buttons := slices.Sorted(maps.Keys(e.keys)), slices.Sorted(maps.Keys(e.buttons))
	for range 2 {
		if err := e.Identity(); err != nil {
			if errors.Is(err, ErrEnded) {
				e.result.ReleaseState = p.InstanceEnded
				return
			}
			break
		}
		deadline := time.Now().Add(175 * time.Millisecond)
		if !e.cleanupDeadline.IsZero() && deadline.After(e.cleanupDeadline) {
			deadline = e.cleanupDeadline
		}
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		err := e.Release(ctx, keys, buttons, e.Identity)
		cancel()
		if err == nil {
			e.result.ReleaseState = p.Released
			return
		}
		if errors.Is(err, ErrEnded) {
			e.result.ReleaseState = p.InstanceEnded
			return
		}
	}
	if errors.Is(e.Identity(), ErrEnded) {
		e.result.ReleaseState = p.InstanceEnded
		return
	}
	e.Warn()
}

func checkBatchSize(out p.ConsoleBatchResult) error {
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if len(b) > MaxImageBytes {
		return thumb.ErrImageBudget
	}
	return nil
}

func BatchFailure(err error, state string) string {
	if state == p.ReleaseUnconfirmed {
		return state
	}
	if code := errorCode(err); code != "" && code != "error" {
		return code
	}
	if errors.Is(err, thumb.ErrImageBudget) {
		return "frame_budget"
	}
	return "step_failed"
}
