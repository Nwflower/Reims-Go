package console

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/thumb"
)

type keyReport struct {
	code uint16
	down bool
}

type pointerReport struct {
	x, y    uint32
	buttons uint8
	scroll  int32
}

type fyRunRecorder struct {
	keys     []keyReport
	pointers []pointerReport
	frame    []byte
	onKey    func(context.Context, bool) error
}

func (r *fyRunRecorder) WithDialCheck(ctx context.Context, verify func() error) context.Context {
	if err := verify(); err != nil {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return cancelled
	}
	return ctx
}

func (r *fyRunRecorder) HIDUsage(key string) (uint16, error) {
	code, ok := map[string]uint16{"a": 4, "b": 5, "v": 25, "meta_l": 0xe3, "meta_r": 0xe7, "shift": 0xe1, "ctrl": 0xe0}[key]
	if !ok {
		return 0, errors.New("unknown key")
	}
	return code, nil
}
func (r *fyRunRecorder) PointerAvailable(ctx context.Context) (bool, error) { return true, ctx.Err() }
func (r *fyRunRecorder) ScreenshotPNG(ctx context.Context) ([]byte, error)  { return r.frame, ctx.Err() }
func (r *fyRunRecorder) SendKey(ctx context.Context, usage uint16, down bool) error {
	r.keys = append(r.keys, keyReport{usage, down})
	if r.onKey != nil {
		return r.onKey(ctx, down)
	}
	return ctx.Err()
}
func (r *fyRunRecorder) SendPointer(ctx context.Context, x, y uint32, buttons uint8, scroll int32) error {
	r.pointers = append(r.pointers, pointerReport{x, y, buttons, scroll})
	return ctx.Err()
}

func newFyRunManager(t *testing.T) (*Manager, *fyRunRecorder, string) {
	t.Helper()
	r := &fyRunRecorder{}
	dir := t.TempDir()
	m := NewManagerWithResolver(func(context.Context, string) string { return "fyrun://test" }).WithFyRun(func(endpoint string) FyRunClient {
		if endpoint != "test" {
			t.Errorf("unexpected endpoint %q", endpoint)
		}
		return r
	})
	t.Cleanup(m.Close)
	return m, r, dir
}

func TestFyRunEndpointSelection(t *testing.T) {
	pipe := `\\.\pipe\reims-fyrun-012345`
	for endpoint, want := range map[string]string{
		pipe: pipe, "pipe:" + pipe: pipe, "fyrun://" + pipe: pipe,
		"fyrun:///tmp/guest": "/tmp/guest", "unix:/vm/fyrun.sock": "/vm/fyrun.sock",
	} {
		got, ok := fyRunEndpoint(endpoint)
		if !ok || got != want {
			t.Errorf("endpoint %q -> %q, %t", endpoint, got, ok)
		}
	}
	if _, ok := fyRunEndpoint("/vm/qmp.sock"); ok {
		t.Fatal("QMP misclassified")
	}
	m := NewManagerWithResolver(func(context.Context, string) string { return pipe })
	defer m.Close()
	if err := m.SendKey(t.Context(), t.TempDir(), "a", true); err == nil || !strings.Contains(err.Error(), "FyRun") {
		t.Fatal("missing adapter must not fall back to QMP", err)
	}
}

func TestFyRunScreenshotAndBatchGeometry(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	path := filepath.Join(dir, "shot.frame")
	var buf bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	pixel := color.NRGBA{R: 1, G: 2, B: 3, A: 255}
	img.SetNRGBA(2, 1, pixel)
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	r.frame = buf.Bytes()
	if format, err := m.Screendump(t.Context(), dir, path); err != nil || format != "png" {
		t.Fatal(format, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, r.frame) {
		t.Fatal(err, len(got))
	}
	if format, err := m.ScreendumpDisplay(t.Context(), dir, path, "gfx", 0); err != nil || format != "png" {
		t.Fatal(format, err)
	}
	if _, err := m.ScreendumpDisplay(t.Context(), dir, path, "gfx", 1); err == nil {
		t.Fatal("unexpected second head")
	}
	err := m.WithSession(t.Context(), dir, func(s *Session) error {
		if err := s.PointerAvailable(); err != nil {
			return err
		}
		format, err := s.Screendump(path)
		if err != nil || format != "ppm" {
			t.Fatal(format, err)
		}
		frame, err := thumb.Load(path, format)
		if err != nil || frame.Bounds() != img.Bounds() || color.NRGBAModel.Convert(frame.At(2, 1)) != pixel {
			t.Fatal("unexpected P6 pixels", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestFyRunPointerReports(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	ctx := t.Context()
	if ok, err := m.PointerAvailable(ctx, dir); !ok || err != nil {
		t.Fatal(ok, err)
	}
	err := errors.Join(
		m.MouseButtonAt(ctx, dir, 100, 25, 101, 51, "left", true),
		m.MouseButton(ctx, dir, "right", true),
		m.MouseMove(ctx, dir, 0, 1, 1, 2),
		m.MouseButton(ctx, dir, "middle", true),
		m.MouseScroll(ctx, dir, 2, false),
		m.MouseScroll(ctx, dir, -1, false),
		m.ReleaseInputs(ctx, dir, nil, []string{"left", "middle"}),
		m.MouseButton(ctx, dir, "right", false),
	)
	if err != nil {
		t.Fatal(err)
	}
	if m.MouseMove(ctx, dir, 2, 0, 2, 1) == nil || m.MouseScroll(ctx, dir, 1, true) == nil {
		t.Fatal("accepted out-of-range or horizontal input")
	}
	want := []pointerReport{
		{32767, 16384, 1, 0}, {32767, 16384, 3, 0}, {0, 32767, 3, 0}, {0, 32767, 7, 0},
		{0, 32767, 7, -1}, {0, 32767, 7, -1}, {0, 32767, 7, 1}, {0, 32767, 2, 0}, {0, 32767, 0, 0},
	}
	if !slices.Equal(r.pointers, want) {
		t.Fatalf("got %v, want %v", r.pointers, want)
	}
}

func TestFyRunKeysAndLifecycleRelease(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	ctx := t.Context()
	if err := m.PressKey(ctx, dir, "a", "cmd"); err != nil {
		t.Fatal(err)
	}
	if n, err := m.TypeText(ctx, dir, "B", nil); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if err := errors.Join(m.SendKey(ctx, dir, "ctrl", true), m.MouseButtonAt(ctx, dir, 1, 1, 2, 2, "left", true), m.Forget(ctx, dir), m.SendKey(ctx, dir, "a", true)); err != nil {
		t.Fatal(err)
	}
	m.Close()
	want := []keyReport{{0xe3, true}, {4, true}, {4, false}, {0xe3, false}, {0xe1, true}, {5, true}, {5, false}, {0xe1, false}, {0xe0, true}, {0xe0, false}, {4, true}, {4, false}}
	if !slices.Equal(r.keys, want) || !slices.Equal(r.pointers, []pointerReport{{32767, 32767, 1, 0}, {32767, 32767, 0, 0}}) {
		t.Fatal(r.keys, r.pointers)
	}
}

func TestFyRunBatchReleasesOnlyItsOwnInputs(t *testing.T) {
	for _, cancelBatch := range []bool{false, true} {
		m, r, dir := newFyRunManager(t)
		ctx, cancel := context.WithCancel(t.Context())
		if err := m.SendKey(ctx, dir, "ctrl", true); err != nil {
			t.Fatal(err)
		}
		err := m.WithSession(ctx, dir, func(s *Session) error {
			if err := qmp.PressKeys(s, "shift", "a"); err != nil {
				return err
			}
			if err := qmp.MouseButtonAt(s, 1, 0, 2, 2, "middle", true); err != nil {
				return err
			}
			if cancelBatch {
				cancel()
			}
			return nil
		})
		cancel()
		if cancelBatch && !errors.Is(err, context.Canceled) || !cancelBatch && err != nil {
			t.Fatal(err)
		}
		want := []keyReport{{0xe0, true}, {0xe1, true}, {4, true}, {4, false}, {0xe1, false}}
		if !slices.Equal(r.keys, want) || !slices.Equal(r.pointers, []pointerReport{{32767, 0, 4, 0}, {32767, 0, 0, 0}}) {
			t.Fatal(r.keys, r.pointers)
		}
		if err := m.ReleaseInputs(t.Context(), dir, []string{"ctrl"}, nil); err != nil {
			t.Fatal(err)
		}
		m.Close()
		if !slices.Equal(r.keys, append(want, keyReport{0xe0, false})) {
			t.Fatal(r.keys)
		}
	}
}

func TestFyRunLostDownRecovery(t *testing.T) {
	for _, bound := range []bool{false, true} {
		m, r, dir := newFyRunManager(t)
		ctx, cancel := context.WithCancel(t.Context())
		checks := 0
		if bound {
			ctx = BindInput(ctx, "instance", func(context.Context) error { return nil }, func() error { checks++; return nil }, nil)
		}
		r.onKey = func(call context.Context, down bool) error {
			if down {
				cancel()
				return io.ErrUnexpectedEOF
			}
			if deadline, ok := call.Deadline(); !ok || time.Until(deadline) > 350*time.Millisecond || call.Err() != nil {
				t.Error("unbounded or cancelled release")
			}
			return nil
		}
		err := m.PressKey(ctx, dir, "a", "ctrl")
		cancel()
		if err == nil || bound && checks < 2 || !slices.Equal(r.keys, []keyReport{{0xe0, true}, {0xe0, false}}) {
			t.Fatal(err, checks, r.keys)
		}
		m.Close()
	}
}

func TestFyRunBoundInvalidKeyReleasesModifier(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	ctx := BindInput(t.Context(), "guest", func(context.Context) error { return nil }, func() error { return nil }, func() { t.Error("unexpected release warning") })
	err := m.PressKey(ctx, dir, "Unidentified", "MetaRight")
	if err == nil || strings.Contains(err.Error(), "release_unconfirmed") || !slices.Equal(r.keys, []keyReport{{0xe7, true}, {0xe7, false}}) {
		t.Fatal(err, r.keys)
	}
}

func TestFyRunDoesNotReleaseIntoReplacement(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	ended := false
	ctx := BindInput(t.Context(), "old", func(context.Context) error { return nil }, func() error {
		if ended {
			return errors.New("original guest ended")
		}
		return nil
	}, nil)
	if err := m.SendKey(ctx, dir, "a", true); err != nil {
		t.Fatal(err)
	}
	ended = true
	m.Close()
	if !slices.Equal(r.keys, []keyReport{{4, true}}) {
		t.Fatal(r.keys)
	}
}

func TestFyRunForgetReleasesBeforeGenerationChange(t *testing.T) {
	m, r, dir := newFyRunManager(t)
	gen := m.Generation(dir)
	ctx := BindInput(t.Context(), "live", func(context.Context) error { return nil }, func() error {
		if m.Generation(dir) != gen {
			return errors.New("generation changed")
		}
		return nil
	}, nil)
	if err := m.SendKey(ctx, dir, "shift", true); err != nil {
		t.Fatal(err)
	}
	if err := m.Forget(ctx, dir); err != nil || m.Generation(dir) == gen || !slices.Equal(r.keys, []keyReport{{0xe1, true}, {0xe1, false}}) {
		t.Fatal(err, m.Generation(dir), r.keys)
	}
}
