package loginshutdown

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
)

type shutdownRecorder struct {
	commands []string
	onHold   func()
}

func (r *shutdownRecorder) Execute(command string, args any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	r.commands = append(r.commands, command+" "+string(raw))
	if r.onHold != nil && len(r.commands) == 1 {
		r.onHold()
	}
	return nil
}

func TestFindLoginPowerIcon(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	draw.Draw(frame, frame.Bounds(), image.NewUniform(color.Gray{Y: 61}), image.Point{}, draw.Src)
	if _, _, ok := findLoginPowerIcon(frame); ok {
		t.Fatal("recognized a blank status bar as the power icon")
	}
	top := image.Pt(1874, 9)
	for y, row := range powerIconMask {
		for x, pixel := range row {
			tone := uint8(61)
			switch pixel {
			case '#':
				tone = 235
			case '+':
				tone = 148
			}
			frame.Set(top.X+x, top.Y+y, color.Gray{Y: tone})
		}
	}
	got, scale, ok := findLoginPowerIcon(frame)
	if got != (image.Pt(1880, 15)) || scale != 1 || !ok {
		t.Fatalf("power icon = %v at %dx, detected %v", got, scale, ok)
	}
}

func TestShutdownMenuEntryRequiresNativeMenuRows(t *testing.T) {
	lines := []ocr.Line{
		{Text: "Restart", Rect: image.Rect(95, 125, 235, 155)},
		{Text: "Shut Down", Rect: image.Rect(95, 200, 305, 230)},
		{Text: "SIeep", Rect: image.Rect(95, 275, 195, 305)},
	}
	p, ok := shutdownMenuEntry(lines)
	if !ok || p != (image.Pt(200, 215)) {
		t.Fatalf("entry = %v, detected %v", p, ok)
	}
	if _, ok := shutdownMenuEntry(lines[1:]); ok {
		t.Fatal("selected an unconfirmed Shut Down label")
	}
	lines[2].Rect = lines[2].Rect.Add(image.Pt(0, 200))
	if _, ok := shutdownMenuEntry(lines); ok {
		t.Fatal("selected a label from an unrelated layout")
	}
}

func TestLoginClockRequiresLargeCenteredTime(t *testing.T) {
	bounds := image.Rect(0, 0, 512, 168)
	clock := image.Rect(166, 49, 340, 110)
	for _, tc := range []struct {
		text string
		rect image.Rectangle
		want bool
	}{
		{"7:58", clock, true}, {"23：59", clock, true}, {"7:58 PM", clock, true},
		{"7:58", image.Rect(210, 70, 236, 80), false}, {"7:58", image.Rect(5, 49, 111, 110), false},
		{"Restart", clock, false}, {"24:15", clock, false},
	} {
		if got := hasLoginClock([]ocr.Line{{Text: tc.text, Rect: tc.rect}}, bounds); got != tc.want {
			t.Errorf("clock %q at %v = %v", tc.text, tc.rect, got)
		}
	}
}

func TestPowerMenuClickRejectsChangedFrame(t *testing.T) {
	a := image.NewRGBA(image.Rect(0, 0, 100, 50))
	b := image.NewRGBA(a.Bounds())
	target := image.Rect(10, 10, 60, 40)
	if !samePowerMenuArea(a, b, target) {
		t.Fatal("rejected unchanged menu")
	}
	draw.Draw(b, image.Rect(25, 15, 45, 35), image.White, image.Point{}, draw.Src)
	if samePowerMenuArea(a, b, target) || samePowerMenuArea(a, image.NewRGBA(image.Rect(0, 0, 90, 50)), target) {
		t.Fatal("accepted changed or resized menu")
	}
}

func TestLoginPowerMenuFallback(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 640, 400))
	menu := loginPowerMenu{icon: image.Pt(600, 15), scale: 1, clockRegion: image.Rect(160, 24, 480, 135)}
	capture := func() (image.Image, error) { return frame, nil }

	t.Run("unavailable OCR leaves the power button available", func(t *testing.T) {
		q := &shutdownRecorder{}
		recognize := func(context.Context, image.Image) (ocr.Result, error) {
			return ocr.Result{}, errors.New("OCR unavailable")
		}
		handled, err := menu.tryShutdown(context.Background(), q, frame, capture, recognize)
		if handled || err != nil || len(q.commands) != 0 {
			t.Fatalf("handled=%v err=%v input=%v", handled, err, q.commands)
		}
	})

	t.Run("cancellation after the action press does not request power again", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		q := &shutdownRecorder{onHold: cancel}
		recognize := func(context.Context, image.Image) (ocr.Result, error) {
			return ocr.Result{Lines: []ocr.Line{
				{Text: "Restart", Rect: image.Rect(95, 125, 235, 155)},
				{Text: "Shut Down", Rect: image.Rect(95, 200, 305, 230)},
				{Text: "Sleep", Rect: image.Rect(95, 275, 195, 305)},
			}}, nil
		}
		handled, err := menu.tryShutdown(ctx, q, frame, capture, recognize)
		if !handled || !errors.Is(err, context.Canceled) || len(q.commands) != 2 {
			t.Fatalf("handled=%v err=%v input=%v", handled, err, q.commands)
		}
	})
}
