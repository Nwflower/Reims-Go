package vmuse

import (
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/qmp"
	p "github.com/Nwflower/reims-go/pkg/pluginproto"
)

type Plan struct {
	steps         []p.ConsoleStep
	Write, Screen bool
}

func (plan Plan) Permissions() []string {
	var perms []string
	if plan.Write {
		perms = append(perms, "qmp:write")
	}
	if plan.Screen {
		perms = append(perms, "vm:screen")
	}
	return perms
}

func captureParams(s p.ConsoleStep) p.ScreenshotParams {
	return p.ScreenshotParams{CoordSpace: s.CoordSpace, Region: s.Region, Format: s.Format, Width: s.Width, Height: s.Height, MaxEdge: s.MaxEdge}
}

// Compile checks the entire plan, including aliases and implicit transitions,
// before opening the console. Native bounds are checked after the first header.
func Compile(req p.ConsoleBatchParams) (Plan, error) {
	if req.Version != p.ConsoleBatchVersion || strings.TrimSpace(req.VM) == "" || len(req.Steps) == 0 || len(req.Steps) > 32 {
		return Plan{}, errors.New("invalid console batch version, VM or step count")
	}
	plan := Plan{steps: slices.Clone(req.Steps)}
	held := map[string]bool{}
	frames, ms := 0, 0
	for i := range plan.steps {
		s := &plan.steps[i]
		if err := validateFields(*s); err != nil {
			return Plan{}, fmt.Errorf("step %d: %w", i, err)
		}
		if s.DurationMS < 0 || s.DurationMS > 2000 {
			return Plan{}, errors.New("invalid duration")
		}
		if _, err := ValidateShot(captureParams(*s)); err != nil {
			return Plan{}, err
		}
		if s.Action != "capture" && (s.Region != nil || s.MaxEdge != nil || s.Format != "") {
			return Plan{}, errors.New("capture options on non-capture step")
		}
		switch s.Action {
		case "capture":
			frames++
			plan.Screen = true
			if s.MaxEdge == nil {
				s.MaxEdge = new(int)
			}
			s.Format, _ = ValidateShot(captureParams(*s))
			continue
		case "wait":
			if s.DurationMS == 0 {
				return Plan{}, errors.New("empty wait")
			}
			ms += s.DurationMS
			continue
		case "mouse_move", "mouse_down", "mouse_up", "click", "double_click", "drag":
			if s.CoordSpace == "" && s.Width > 0 {
				s.CoordSpace = "image"
			}
			if s.Action != "mouse_move" {
				if s.Button == "" {
					s.Button = "left"
				}
				if s.Button != "left" && s.Button != "right" && s.Button != "middle" {
					return Plan{}, errors.New("invalid mouse button")
				}
				name := "button/" + s.Button
				if held[name] != (s.Action == "mouse_up") {
					return Plan{}, errors.New("unbalanced mouse button")
				}
				held[name] = s.Action == "mouse_down"
				if s.Action == "click" || s.Action == "double_click" || s.Action == "drag" {
					if s.DurationMS == 0 {
						s.DurationMS = 40
					}
					ms += s.DurationMS
					if s.Action == "double_click" {
						ms += 80 + s.DurationMS
					}
				}
			}
		case "scroll":
			if s.Delta == 0 || s.Delta < -120 || s.Delta > 120 {
				return Plan{}, errors.New("invalid scroll delta")
			}
			ms += 15 * (max(s.Delta, -s.Delta) - 1)
		case "key", "key_down", "key_up":
			if len(s.Modifiers) > 8 {
				return Plan{}, errors.New("too many modifiers")
			}
			code, err := qmp.NormalizeHeldKey(s.Key)
			if err != nil || !knownKey(code) {
				return Plan{}, fmt.Errorf("invalid key in step %d", i)
			}
			s.Key = code
			s.Modifiers = slices.Clone(s.Modifiers)
			for j, m := range s.Modifiers {
				s.Modifiers[j], err = qmp.NormalizeModifier(m)
				if err != nil {
					return Plan{}, errors.New("invalid key modifier")
				}
			}
			codes := keyCodes(*s)
			for j, k := range codes {
				if slices.Contains(codes[:j], k) || held[k] != (s.Action == "key_up") {
					return Plan{}, errors.New("unbalanced key")
				}
				held[k] = s.Action == "key_down"
			}
			if s.Action == "key" {
				if s.DurationMS == 0 {
					s.DurationMS = 25
				}
				ms += s.DurationMS
			}
		default:
			return Plan{}, fmt.Errorf("unsupported action at step %d", i)
		}
		plan.Write = true
	}
	for _, down := range held {
		if down {
			return Plan{}, errors.New("batch leaves inputs held")
		}
	}
	if frames > 8 || ms >= 1800 || !plan.Write && !plan.Screen {
		return Plan{}, errors.New("invalid batch duration or frame count")
	}
	return plan, nil
}

func validateFields(s p.ConsoleStep) error {
	pointer := s.Action == "mouse_move" || s.Action == "mouse_down" || s.Action == "mouse_up" || s.Action == "click" || s.Action == "double_click" || s.Action == "drag"
	key := s.Action == "key" || s.Action == "key_down" || s.Action == "key_up"
	press := s.Action == "click" || s.Action == "double_click" || s.Action == "drag" || s.Action == "key"
	switch {
	case !key && (s.Key != "" || len(s.Modifiers) > 0):
		return errors.New("unexpected key fields")
	case s.Action != "scroll" && (s.Horizontal || s.Delta != 0):
		return errors.New("unexpected scroll fields")
	case s.Action != "drag" && (s.ToX != 0 || s.ToY != 0):
		return errors.New("unexpected drag destination")
	case (!pointer || s.Action == "mouse_move") && s.Button != "":
		return errors.New("unexpected button")
	case !pointer && (s.X != 0 || s.Y != 0):
		return errors.New("unexpected pointer position")
	case !pointer && s.Action != "capture" && (s.Width != 0 || s.Height != 0 || s.CoordSpace != ""):
		return errors.New("unexpected reference dimensions")
	case !press && s.Action != "wait" && s.DurationMS != 0:
		return errors.New("unexpected duration")
	}
	return nil
}

func keyCodes(s p.ConsoleStep) []string { return append(slices.Clone(s.Modifiers), s.Key) }
func knownKey(code string) bool {
	if len(code) == 1 && code != "_" {
		return true
	}
	return strings.Contains(" shift shift_r alt alt_r ctrl ctrl_r menu esc minus equal backspace tab bracket_left bracket_right ret semicolon apostrophe grave_accent backslash comma dot slash asterisk spc caps_lock f1 f2 f3 f4 f5 f6 f7 f8 f9 f10 f11 f12 num_lock scroll_lock kp_divide kp_multiply kp_subtract kp_add kp_enter kp_decimal kp_0 kp_1 kp_2 kp_3 kp_4 kp_5 kp_6 kp_7 kp_8 kp_9 print sysrq less home pgup page_up page_down pgdn end left up down right insert delete pause meta_l meta_r compose ", " "+code+" ")
}

func point(s p.ConsoleStep, x, y int, size image.Point) (image.Point, error) {
	ref := size
	switch s.CoordSpace {
	case "image":
		ref = image.Pt(s.Width, s.Height)
	case "norm":
		ref = image.Pt(p.NormalizedExtent, p.NormalizedExtent)
	}
	if !image.Pt(x, y).In(image.Rectangle{Max: ref}) {
		return image.Point{}, errors.New("pointer outside display")
	}
	scale := func(v, n, d int) int {
		if n == 1 {
			return 0
		}
		return int((int64(v)*int64(d-1) + int64(n-1)/2) / int64(n-1))
	}
	return image.Pt(scale(x, ref.X, size.X), scale(y, ref.Y, size.Y)), nil
}

func (plan Plan) checkBounds(size image.Point) error {
	for _, s := range plan.steps {
		switch s.Action {
		case "capture":
			o := shotOptions(captureParams(s), size, s.Format, 0)
			if o.Region != nil && !o.Region.Overlaps(image.Rectangle{Max: size}) {
				return errors.New("region outside display")
			}
		case "mouse_move", "mouse_down", "mouse_up", "click", "double_click", "drag":
			if _, err := point(s, s.X, s.Y, size); err != nil {
				return err
			}
			if s.Action == "drag" {
				if _, err := point(s, s.ToX, s.ToY, size); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
