package console

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Reuse the existing gesture builders, including their framebuffer scaling,
// key ordering and wheel pacing. They emit both []any and []map[string]any.
type inputReport struct {
	Events []struct {
		Type string `json:"type"`
		Data struct {
			Down *bool `json:"down"`
			Key  struct {
				Type string `json:"type"`
				Data string `json:"data"`
			} `json:"key"`
			Axis   string  `json:"axis"`
			Value  *uint32 `json:"value"`
			Button string  `json:"button"`
		} `json:"data"`
	} `json:"events"`
}

func (s *fyRunSession) Execute(command string, args any) error {
	if command != "input-send-event" {
		return fmt.Errorf("unsupported FyRun command %q", command)
	}
	if err := s.check(); err != nil {
		return err
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var report inputReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return err
	}
	if len(report.Events) == 0 {
		return errors.New("empty input report")
	}
	type transition struct {
		usage uint16
		down  bool
	}
	var keys []transition
	var keyParseErr error
	hasPress := false
	x, y, buttons := s.x, s.y, s.buttons
	var scroll int32
	var pointer bool
	for _, event := range report.Events {
		d := event.Data
		switch event.Type {
		case "key":
			if d.Down == nil || d.Key.Type != "qcode" {
				return errors.New("expected QKeyCode transition")
			}
			if *d.Down {
				hasPress = true
			}
			usage, err := s.client.HIDUsage(d.Key.Data)
			if err != nil {
				if *d.Down {
					return err
				}
				// Release-only reports must still release every other held input.
				keyParseErr = errors.Join(keyParseErr, err)
				continue
			}
			keys = append(keys, transition{usage, *d.Down})
		case "abs":
			if d.Value == nil || *d.Value > 32767 {
				return errors.New("invalid absolute pointer coordinate")
			}
			switch d.Axis {
			case "x":
				x = *d.Value
			case "y":
				y = *d.Value
			default:
				return fmt.Errorf("unsupported pointer axis %q", d.Axis)
			}
			pointer = true
		case "btn":
			if d.Down == nil {
				return errors.New("missing button state")
			}
			switch d.Button {
			case "wheel-up", "wheel-down":
				// USB wheel reports are relative, positive upwards. The
				// matching button-up must not inject a second notch.
				if *d.Down {
					if d.Button == "wheel-up" {
						scroll++
					} else {
						scroll--
					}
					pointer = true
				}
			case "wheel-left", "wheel-right":
				return errors.New("FyRun tablet does not support horizontal scrolling")
			default:
				mask := map[string]uint8{"left": 1, "right": 2, "middle": 4}[d.Button]
				if mask == 0 {
					return fmt.Errorf("unsupported FyRun button %q", d.Button)
				}
				if *d.Down {
					buttons |= mask
				} else {
					buttons &^= mask
				}
				pointer = true
			}
		default:
			return fmt.Errorf("unsupported FyRun input event %q", event.Type)
		}
	}
	// Validate the entire report first. Keep releasing the remaining inputs
	// if a press or earlier release fails, but never continue a partially
	// applied press.
	if hasPress && keyParseErr != nil {
		return keyParseErr
	}
	var result error
	for _, k := range keys {
		if k.down && result != nil {
			continue
		}
		if err := s.key(k.usage, k.down); err != nil {
			result = errors.Join(result, err)
		}
	}
	if pointer {
		if result != nil {
			if released := s.buttons &^ buttons; released != 0 {
				result = errors.Join(result, s.pointer(s.x, s.y, s.buttons&^released, 0))
			}
		} else {
			result = errors.Join(result, s.pointer(x, y, buttons, scroll))
		}
	}
	return errors.Join(keyParseErr, result)
}

func (s *fyRunSession) key(usage uint16, down bool) error {
	if err := s.check(); err != nil {
		return err
	}
	// A lost acknowledgement can still mean the guest saw the press.
	if down {
		s.held[usage] = true
	}
	if err := s.client.SendKey(s.ctx, usage, down); err != nil {
		return err
	}
	if !down {
		delete(s.held, usage)
	}
	return nil
}

func (s *fyRunSession) pointer(x, y uint32, buttons uint8, scroll int32) error {
	if err := s.check(); err != nil {
		return err
	}
	s.x, s.y = x, y
	s.buttons |= buttons
	if err := s.client.SendPointer(s.ctx, x, y, buttons, scroll); err != nil {
		return err
	}
	s.buttons = buttons
	return nil
}
