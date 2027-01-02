package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ConsoleClient sends one JSON line per local control connection. Endpoint
// is the native pipe or Unix socket returned by ControlEndpoint.
type ConsoleClient struct {
	Endpoint string
	dial     func(context.Context, string) (net.Conn, error)
}

// WithDial returns a copy of c that dials through fn instead of the default IPC transport.
func (c ConsoleClient) WithDial(fn func(context.Context, string) (net.Conn, error)) ConsoleClient {
	c.dial = fn
	return c
}

type consoleDialCheck struct{}

// WithDialCheck binds an instance check to each new connection. In particular,
// a release must not reach a replacement VM that reused the same pipe name.
func (ConsoleClient) WithDialCheck(ctx context.Context, verify func() error) context.Context {
	return context.WithValue(ctx, consoleDialCheck{}, verify)
}

type DisplayInfo struct {
	Width      uint32 `json:"width"`
	Height     uint32 `json:"height"`
	Active     bool   `json:"active"`
	FrameCount uint64 `json:"frame_count"`
}

type ConsoleStatus struct {
	State     string `json:"state"`
	CPUs      uint16 `json:"cpus"`
	MemoryMiB uint64 `json:"memory_mib"`
	ElapsedMS uint64 `json:"elapsed_ms"`
	VMExits   uint64 `json:"vm_exits"`
	Forwards  []struct {
		Proto string `json:"proto"`
		Host  string `json:"host"`
		Guest uint16 `json:"guest"`
	} `json:"forwards"`
}

func (c ConsoleClient) rpc(ctx context.Context, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	dial := c.dial
	if dial == nil {
		dial = dialControl
	}
	conn, err := dial(ctx, c.Endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	// Interrupt reads immediately on cancellation, leaving time for a fresh
	// release-only connection within the batch cleanup budget.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if verify, _ := ctx.Value(consoleDialCheck{}).(func() error); verify != nil {
		if err := verify(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := callRPCOnConn(ctx, conn, method, params)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return fmt.Errorf("fyrun %s: missing result", method)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c ConsoleClient) DisplayInfo(ctx context.Context) (DisplayInfo, error) {
	var info DisplayInfo
	err := c.rpc(ctx, "display.info", nil, &info)
	return info, err
}

// PointerAvailable checks the active scanout without injecting a test event.
// FyRun reports a missing tablet on the first actual input.pointer request.
func (c ConsoleClient) PointerAvailable(ctx context.Context) (bool, error) {
	info, err := c.DisplayInfo(ctx)
	return info.Active && info.Width != 0 && info.Height != 0, err
}

func (c ConsoleClient) ScreenshotPNG(ctx context.Context) (data []byte, err error) {
	// FyRun exclusively publishes a new file. A private directory reserves
	// a unique name without creating the destination or racing an unlink.
	dir, err := os.MkdirTemp("", "reims-fyrun-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if cleanup := os.RemoveAll(dir); cleanup != nil {
			err = errors.Join(err, cleanup)
		}
	}()
	path := filepath.Join(dir, "frame.png")
	if err := c.rpc(ctx, "display.screenshot", map[string]string{"path": path}, nil); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func (c ConsoleClient) SendKey(ctx context.Context, hidUsage uint16, pressed bool) error {
	return c.rpc(ctx, "input.key", map[string]any{"code": hidUsage, "pressed": pressed}, nil)
}

func (c ConsoleClient) SendPointer(ctx context.Context, x, y uint32, buttons uint8, scroll int32) error {
	return c.rpc(ctx, "input.pointer", map[string]any{"x": x, "y": y, "buttons": buttons, "scroll": scroll}, nil)
}

func (c ConsoleClient) Status(ctx context.Context) (ConsoleStatus, error) {
	var status ConsoleStatus
	err := c.rpc(ctx, "status", nil, &status)
	return status, err
}

func (c ConsoleClient) Shutdown(ctx context.Context, mode string) error {
	if mode != "acpi" && mode != "force" {
		return fmt.Errorf("invalid fyrun shutdown mode %q", mode)
	}
	return c.rpc(ctx, "shutdown", map[string]string{"mode": mode}, nil)
}

func (c ConsoleClient) Reboot(ctx context.Context) error {
	return c.rpc(ctx, "reboot", nil, nil)
}

// HIDUsage maps QKeyCode names, physical DOM KeyboardEvent.code values and
// US punctuation to USB Keyboard/Keypad page 0x07. Shift is a separate key.
func (ConsoleClient) HIDUsage(key string) (uint16, error) {
	if key == " " {
		return 0x2c, nil
	}
	name := strings.ToLower(strings.TrimSpace(key))
	if code, ok := hidKeys[name]; ok {
		return code, nil
	}
	if letter := strings.TrimPrefix(name, "key"); len(letter) == 1 && letter[0] >= 'a' && letter[0] <= 'z' {
		return 4 + uint16(letter[0]-'a'), nil
	}
	for _, p := range []string{"digit", "numpad", "kp_", ""} {
		if digit, ok := strings.CutPrefix(name, p); ok && len(digit) == 1 && digit[0] >= '0' && digit[0] <= '9' {
			base := uint16(0x1e)
			if p == "kp_" || p == "numpad" {
				base = 0x59
			}
			return base + uint16((digit[0]-'0'+9)%10), nil
		}
	}
	if num, ok := strings.CutPrefix(name, "f"); ok {
		if n, err := strconv.Atoi(num); err == nil && n >= 1 && n <= 24 && strconv.Itoa(n) == num {
			if n <= 12 {
				return 0x3a + uint16(n-1), nil
			}
			return 0x68 + uint16(n-13), nil
		}
	}
	return 0, fmt.Errorf("unsupported USB keyboard key %q", key)
}

var hidKeys = map[string]uint16{
	"ret": 0x28, "enter": 0x28, "return": 0x28, "esc": 0x29, "escape": 0x29,
	"backspace": 0x2a, "tab": 0x2b, "spc": 0x2c, "space": 0x2c,
	"minus": 0x2d, "-": 0x2d, "equal": 0x2e, "=": 0x2e,
	"bracket_left": 0x2f, "bracketleft": 0x2f, "[": 0x2f,
	"bracket_right": 0x30, "bracketright": 0x30, "]": 0x30,
	"backslash": 0x31, "\\": 0x31, "semicolon": 0x33, ";": 0x33,
	"apostrophe": 0x34, "quote": 0x34, "'": 0x34, "grave_accent": 0x35, "backquote": 0x35, "`": 0x35,
	"comma": 0x36, ",": 0x36, "dot": 0x37, "period": 0x37, ".": 0x37, "slash": 0x38, "/": 0x38,
	"caps_lock": 0x39, "capslock": 0x39, "print": 0x46, "sysrq": 0x46, "printscreen": 0x46,
	"scroll_lock": 0x47, "scrolllock": 0x47, "pause": 0x48, "insert": 0x49, "home": 0x4a,
	"pgup": 0x4b, "page_up": 0x4b, "pageup": 0x4b, "delete": 0x4c, "del": 0x4c, "end": 0x4d,
	"pgdn": 0x4e, "page_down": 0x4e, "pagedown": 0x4e,
	"right": 0x4f, "arrowright": 0x4f, "left": 0x50, "arrowleft": 0x50,
	"down": 0x51, "arrowdown": 0x51, "up": 0x52, "arrowup": 0x52,
	"num_lock": 0x53, "numlock": 0x53, "kp_divide": 0x54, "numpaddivide": 0x54,
	"kp_multiply": 0x55, "numpadmultiply": 0x55, "kp_subtract": 0x56, "numpadsubtract": 0x56,
	"kp_add": 0x57, "numpadadd": 0x57, "kp_enter": 0x58, "numpadenter": 0x58,
	"kp_decimal": 0x63, "numpaddecimal": 0x63, "less": 0x64, "intlbackslash": 0x64,
	"menu": 0x65, "contextmenu": 0x65, "power": 0x66, "kp_equals": 0x67, "numpadequal": 0x67,
	"ctrl": 0xe0, "ctrl_l": 0xe0, "control": 0xe0, "controlleft": 0xe0,
	"shift": 0xe1, "shift_l": 0xe1, "shiftleft": 0xe1,
	"alt": 0xe2, "alt_l": 0xe2, "altleft": 0xe2, "option": 0xe2, "option_l": 0xe2, "optionleft": 0xe2,
	"meta": 0xe3, "meta_l": 0xe3, "metaleft": 0xe3, "cmd": 0xe3, "cmd_l": 0xe3, "cmdleft": 0xe3,
	"command": 0xe3, "commandleft": 0xe3, "super": 0xe3, "osleft": 0xe3,
	"ctrl_r": 0xe4, "controlright": 0xe4, "shift_r": 0xe5, "shiftright": 0xe5,
	"alt_r": 0xe6, "altright": 0xe6, "option_r": 0xe6, "optionright": 0xe6,
	"meta_r": 0xe7, "metaright": 0xe7, "cmd_r": 0xe7, "cmdright": 0xe7, "commandright": 0xe7, "osright": 0xe7,
}
