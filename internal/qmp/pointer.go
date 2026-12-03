package qmp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// QueryExecutor is the read-only part of a QMP session used by mouse probing.
type QueryExecutor interface {
	Query(command string, args any) (json.RawMessage, error)
}

// MouseInfo describes a QEMU input device returned by query-mice.
type MouseInfo struct {
	Name     string `json:"name"`
	Index    int    `json:"index"`
	Current  bool   `json:"current"`
	Absolute bool   `json:"absolute"`
}

// QueryMice returns the guest input devices currently exposed by QEMU.
func QueryMice(q QueryExecutor) ([]MouseInfo, error) {
	if q == nil {
		return nil, errors.New("QMP session is unavailable")
	}
	data, err := q.Query("query-mice", nil)
	if err != nil {
		return nil, err
	}
	var mice []MouseInfo
	if err := json.Unmarshal(data, &mice); err != nil {
		return nil, fmt.Errorf("decode QMP query-mice: %w", err)
	}
	return mice, nil
}

// HasCurrentAbsoluteMouse reports whether QEMU selected an absolute pointer.
func HasCurrentAbsoluteMouse(mice []MouseInfo) bool {
	for _, mouse := range mice {
		if mouse.Current && mouse.Absolute {
			return true
		}
	}
	return false
}

// MouseMove converts framebuffer coordinates to QEMU's 0..32767 absolute axes.
func MouseMove(q Executor, x, y, width, height int) error {
	if q == nil {
		return errors.New("QMP session is unavailable")
	}
	events, err := mouseMoveEvents(x, y, width, height)
	if err != nil {
		return err
	}
	return q.Execute("input-send-event", map[string]any{"events": events})
}

// MouseButtonAt sends the position and one button transition in the same
// input report, so a press cannot land at the pointer's previous position.
func MouseButtonAt(q Executor, x, y, width, height int, button string, down bool) error {
	if q == nil {
		return errors.New("QMP session is unavailable")
	}
	button = normalizeMouseButton(button)
	if !validMouseButton(button) {
		return fmt.Errorf("unsupported mouse button %q", button)
	}
	events, err := mouseMoveEvents(x, y, width, height)
	if err != nil {
		return err
	}
	return q.Execute("input-send-event", map[string]any{"events": append(events, mouseButtonEvent(button, down))})
}

func mouseMoveEvents(x, y, width, height int) ([]any, error) {
	ax, err := absoluteAxis(x, width)
	if err != nil {
		return nil, fmt.Errorf("mouse x coordinate: %w", err)
	}
	ay, err := absoluteAxis(y, height)
	if err != nil {
		return nil, fmt.Errorf("mouse y coordinate: %w", err)
	}
	return []any{
		map[string]any{"type": "abs", "data": map[string]any{"axis": "x", "value": ax}},
		map[string]any{"type": "abs", "data": map[string]any{"axis": "y", "value": ay}},
	}, nil
}

// MouseButton sends one supported QEMU mouse button transition.
func MouseButton(q Executor, button string, down bool) error {
	if q == nil {
		return errors.New("QMP session is unavailable")
	}
	button = normalizeMouseButton(button)
	if !validMouseButton(button) {
		return fmt.Errorf("unsupported mouse button %q", button)
	}
	return sendMouseButton(q, button, down)
}

// MouseClick presses and releases a mouse button as one serialized QMP job.
func MouseClick(q Executor, button string) error {
	if q == nil {
		return errors.New("QMP session is unavailable")
	}
	button = normalizeMouseButton(button)
	if !validMouseButton(button) {
		return fmt.Errorf("unsupported mouse button %q", button)
	}
	return q.Execute("input-send-event", map[string]any{"events": []any{
		mouseButtonEvent(button, true),
		mouseButtonEvent(button, false),
	}})
}

// MouseScroll sends vertical or horizontal wheel steps. A positive delta means
// down or right, and a negative delta means up or left.
func MouseScroll(q Executor, delta int, horizontal bool) error {
	if q == nil {
		return errors.New("QMP session is unavailable")
	}
	if delta == 0 {
		return nil
	}
	if delta > 120 || delta < -120 {
		return errors.New("mouse scroll exceeds 120 steps")
	}
	steps := delta
	if steps < 0 {
		steps = -steps
	}
	button := "wheel-down"
	if horizontal {
		button = "wheel-right"
	}
	if delta < 0 {
		button = "wheel-up"
		if horizontal {
			button = "wheel-left"
		}
	}
	events := make([]any, 0, steps*2)
	for range steps {
		events = append(events,
			map[string]any{"type": "btn", "data": map[string]any{"down": true, "button": button}},
			map[string]any{"type": "btn", "data": map[string]any{"down": false, "button": button}},
		)
	}
	return q.Execute("input-send-event", map[string]any{"events": events})
}

func absoluteAxis(position, size int) (int, error) {
	if size <= 0 || position < 0 || position >= size {
		return 0, errors.New("coordinate is outside the framebuffer")
	}
	if size == 1 {
		return 0, nil
	}
	return int(math.Round(float64(position) * 32767 / float64(size-1))), nil
}

func validMouseButton(button string) bool {
	switch button {
	case "left", "right", "middle", "wheel-up", "wheel-down", "wheel-left", "wheel-right":
		return true
	default:
		return false
	}
}

func normalizeMouseButton(button string) string {
	return strings.ToLower(strings.TrimSpace(button))
}

func mouseButtonEvent(button string, down bool) map[string]any {
	return map[string]any{"type": "btn", "data": map[string]any{"down": down, "button": button}}
}

func sendMouseButton(q Executor, button string, down bool) error {
	button = normalizeMouseButton(button)
	return q.Execute("input-send-event", map[string]any{"events": []any{mouseButtonEvent(button, down)}})
}
