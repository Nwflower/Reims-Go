package vmuse

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	p "github.com/Nwflower/reims-go/pkg/pluginproto"
)

type slider struct {
	ctx                     context.Context
	inputs, releases, dumps int
	lost, blocked, warned   bool
	changeAt                int
	onInput                 func()
	failRelease             bool
}

func (s *slider) Context() context.Context { return s.ctx }
func (s *slider) PointerAvailable() error  { return nil }
func (s *slider) Execute(cmd string, args any) error {
	if cmd != "input-send-event" {
		return errors.New("unexpected command")
	}
	s.inputs++
	if s.onInput != nil {
		s.onInput()
	}
	if s.lost {
		return errors.New("lost acknowledgement")
	}
	return nil
}
func (s *slider) Release(ctx context.Context, keys, buttons []string, verify func() error) error {
	if err := verify(); err != nil {
		return err
	}
	s.releases++
	_, bounded := ctx.Deadline()
	if !bounded || ctx.Err() != nil || len(buttons) != 1 || buttons[0] != "left" {
		return errors.New("invalid cleanup")
	}
	if s.failRelease {
		return errors.New("no confirmation")
	}
	return nil
}
func (s *slider) Screendump(path string) (string, error) {
	s.dumps++
	w := 80
	if s.dumps == s.changeAt {
		w++
	}
	data := []byte(fmt.Sprintf("P6\n%d 40\n255\n", w))
	rgb := bytes.Repeat([]byte{byte(s.inputs), 42, 67}, w*40)
	return "ppm", os.WriteFile(path, append(data, rgb...), 0600)
}
func (s *slider) guard() Guard {
	return Guard{Instance: "live", Verify: func(ctx context.Context) error {
		if s.blocked {
			return errors.New("permission revoked")
		}
		return ctx.Err()
	}, Identity: func() error { return nil }, Warn: func() { s.warned = true }}
}
func steps(actions ...p.ConsoleStep) p.ConsoleBatchParams {
	return p.ConsoleBatchParams{VM: "vm", Version: 1, Steps: actions}
}
func sliderPlan(t *testing.T) Plan {
	t.Helper()
	shot := p.ConsoleStep{Action: "capture", Format: "png", Region: &p.Region{X: 5, Y: 3, Width: 20, Height: 12}, CoordSpace: "image", Width: 40, Height: 20}
	plan, err := Compile(steps(p.ConsoleStep{Action: "mouse_down", X: 12, Y: 12}, shot, p.ConsoleStep{Action: "mouse_move", X: 24, Y: 12}, shot, p.ConsoleStep{Action: "mouse_up", X: 24, Y: 12}, shot))
	if err != nil {
		t.Fatal(err)
	}
	return plan
}
func TestBatchSlider(t *testing.T) {
	s := &slider{ctx: t.Context()}
	plan := sliderPlan(t)
	out, err := plan.Run(s, t.TempDir(), s.guard())
	if err != nil || out.OperationID == "" || out.ReleaseState != p.Released || out.Executed != 6 || len(out.Frames) != 3 || s.inputs != 3 || s.releases != 0 {
		t.Fatal(out, err)
	}
	for i, f := range out.Frames {
		data, err := base64.StdEncoding.DecodeString(f.Data)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		r, _, _, _ := img.At(0, 0).RGBA()
		if int(r>>8) != i+1 || img.Bounds().Size() != image.Pt(40, 24) || *f.AppliedRegion != (p.Region{X: 10, Y: 6, Width: 40, Height: 24}) {
			t.Fatalf("frame %d: wrong state or coordinates", i)
		}
	}
}
func TestBatchInterrupt(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		releases    int
	}{
		{"takeover", p.Released, 1}, {"canceled", p.Released, 1}, {"revoked", p.Released, 1}, {"stopped", p.InstanceEnded, 0}, {"reused", p.InstanceEnded, 0}, {"resized", p.Released, 1}, {"lostDown", p.Released, 1}, {"lostRelease", p.ReleaseUnconfirmed, 2}, {"unknown", p.ReleaseUnconfirmed, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls Calls
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, stop := calls.Start(parent, "vm", nil)
			defer stop()
			s := &slider{ctx: ctx}
			g := s.guard()
			s.onInput = func() {
				switch tc.name {
				case "takeover":
					calls.Cancel("vm")
				case "canceled":
					cancel()
				case "revoked":
					s.blocked = true
				case "lostRelease":
					s.blocked = true
					s.failRelease = true
				case "lostDown":
					s.lost = true
				case "resized":
					s.changeAt = s.dumps + 1
				}
			}
			if tc.name == "stopped" || tc.name == "reused" || tc.name == "unknown" {
				g.Identity = func() error {
					if s.inputs == 0 {
						return nil
					}
					if tc.name == "unknown" {
						return errors.New("identity unavailable")
					}
					return ErrEnded
				}
			}
			out, err := sliderPlan(t).Run(s, t.TempDir(), g)
			if err == nil || out.Error == "" || out.Executed > 1 || s.inputs != 1 || out.ReleaseState != tc.state || s.releases != tc.releases || s.warned != (tc.state == p.ReleaseUnconfirmed) || len(out.Frames) > 0 {
				t.Fatalf("%+v %v %+v", out, err, s)
			}
		})
	}
}
func TestBatchRejectsInvalidPlanBeforeInput(t *testing.T) {
	key := p.ConsoleStep{Action: "key", Key: "a"}
	shots := make([]p.ConsoleStep, 9)
	for i := range shots {
		shots[i].Action = "capture"
	}
	for _, req := range []p.ConsoleBatchParams{
		steps(append([]p.ConsoleStep{key}, shots...)...), steps(make([]p.ConsoleStep, 33)...),
		steps(key, p.ConsoleStep{Action: "wait", DurationMS: 2000}), steps(key, p.ConsoleStep{Action: "key_down", Key: "b"}),
		steps(key, p.ConsoleStep{Action: "wait", DurationMS: 1, Key: "x"}), steps(key, p.ConsoleStep{Action: "capture", Button: "right"}),
		steps(key, p.ConsoleStep{Action: "mouse_up"}), steps(key, p.ConsoleStep{Action: "bogus"}),
		steps(key, p.ConsoleStep{Action: "key", Key: "invalid"}), steps(key, p.ConsoleStep{Action: "capture", Format: "gif"}),
	} {
		if _, err := Compile(req); err == nil {
			t.Fatal(req)
		}
	}
	plan, err := Compile(steps(key, p.ConsoleStep{Action: "click", X: 999}))
	if err != nil {
		t.Fatal(err)
	}
	s := &slider{ctx: t.Context()}
	if _, err = plan.Run(s, t.TempDir(), s.guard()); err == nil || s.inputs != 0 {
		t.Fatal("late preflight", err)
	}
}

func TestScreenshotDiffAndBudget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.ppm")
	s := &slider{}
	_, err := s.Screendump(path)
	if err != nil {
		t.Fatal(err)
	}
	req := p.ScreenshotParams{MaxEdge: new(int), Region: &p.Region{X: 250000, Width: 500000, Height: 1000000}, CoordSpace: "norm"}
	shot := func(instance, format string, budget int) p.ScreenshotResult {
		f, err := Screenshot(t.Context(), req, path, "ppm", format, 0, instance, budget)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := shot("one", "png", MaxImageBytes)
	if f.AppliedRegion.X != 20 || f.Width != 40 || f.Data == "" || f.GrayThumb == "" {
		t.Fatal(f)
	}
	req.IfChangedSince = f.FrameID
	same := shot("one", "png", 0)
	payload, _ := json.Marshal(same)
	if !same.Unchanged || same.Data != "" || len(payload) > 2048 {
		t.Fatal(same)
	}
	for _, changed := range []p.ScreenshotResult{shot("two", "png", MaxImageBytes), shot("one", "jpeg", MaxImageBytes), shot("", "png", MaxImageBytes)} {
		if changed.Unchanged || changed.Data == "" {
			t.Fatal(changed)
		}
	}
	s.inputs++
	if _, err = s.Screendump(path); err != nil {
		t.Fatal(err)
	}
	if next := shot("one", "png", MaxImageBytes); next.Data == "" || next.FrameHash == f.FrameHash {
		t.Fatal(next)
	}
	if over, err := Screenshot(t.Context(), req, path, "ppm", "png", 0, "one", 1); err == nil || over.Data != "" {
		t.Fatal("partial image")
	}
	req.MetaOnly = true
	if shot("one", "png", 0).Data != "" {
		t.Fatal("metadata encoded")
	}
	req.MetaOnly = false
	req.ReturnImage = new(bool)
	if shot("one", "png", 0).Data != "" {
		t.Fatal("return_image=false encoded")
	}
}

func TestFrameIDInvalidatedAfterResizeRoundTrip(t *testing.T) {
	ctx := (Binding{display: new(displayState)}).WithDisplay(t.Context())
	path := filepath.Join(t.TempDir(), "resize.ppm")
	s := slider{changeAt: 2}
	req := p.ScreenshotParams{MetaOnly: true}
	for i := range 3 {
		if _, err := s.Screendump(path); err != nil {
			t.Fatal(err)
		}
		out, err := Screenshot(ctx, req, path, "ppm", "png", 0, "live", 0)
		if err != nil || out.Unchanged {
			t.Fatal(i, err, out)
		}
		if i == 0 {
			req.IfChangedSince = out.FrameID
		}
	}
}
