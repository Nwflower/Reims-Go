package fyrun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

func TestConsoleHIDUsage(t *testing.T) {
	var client ConsoleClient
	check := func(name string, want uint16) {
		t.Helper()
		if got, err := client.HIDUsage(name); err != nil || got != want {
			t.Errorf("%q = %#x, %v, want %#x", name, got, err, want)
		}
	}
	for i, ch := range "abcdefghijklmnopqrstuvwxyz" {
		check(string(ch), uint16(4+i))
		check("Key"+strings.ToUpper(string(ch)), uint16(4+i))
	}
	for i, ch := range "1234567890" {
		check(string(ch), uint16(0x1e+i))
		check("Digit"+string(ch), uint16(0x1e+i))
		check("Numpad"+string(ch), uint16(0x59+i))
	}
	for i := range 12 {
		check("F"+strconv.Itoa(i+1), uint16(0x3a+i))
		check("f"+strconv.Itoa(i+13), uint16(0x68+i))
	}
	for code, names := range map[uint16]string{
		0x28: "ret Enter Return", 0x29: "esc Escape", 0x2a: "Backspace", 0x2b: "Tab", 0x2c: "spc Space",
		0x2d: "Minus -", 0x2e: "Equal =", 0x2f: "bracket_left BracketLeft [", 0x30: "bracket_right BracketRight ]",
		0x31: "Backslash \\", 0x33: "Semicolon ;", 0x34: "apostrophe Quote '", 0x35: "grave_accent Backquote `",
		0x36: "Comma ,", 0x37: "dot Period .", 0x38: "Slash /", 0x39: "caps_lock CapsLock",
		0x4a: "Home", 0x4b: "PageUp pgup page_up", 0x4c: "Delete", 0x4d: "End", 0x4e: "PageDown pgdn page_down",
		0x4f: "right ArrowRight", 0x50: "left ArrowLeft", 0x51: "down ArrowDown", 0x52: "up ArrowUp",
		0xe0: "ctrl ControlLeft", 0xe1: "shift ShiftLeft", 0xe2: "alt AltLeft option", 0xe3: "meta_l MetaLeft cmd Command",
		0xe4: "ctrl_r ControlRight", 0xe5: "shift_r ShiftRight", 0xe6: "alt_r AltRight OptionRight", 0xe7: "meta_r MetaRight CmdRight",
	} {
		for _, name := range strings.Fields(names) {
			check(name, code)
		}
	}
	check(" ", 0x2c)
	for _, name := range []string{"", "cmd+a", "DigitA", "Key1", "f25", "f01", "Key", "Unidentified"} {
		if _, err := client.HIDUsage(name); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
	for vk := range uint32(256) {
		if name := qmp.QKeyCode(vk); name != "" {
			if _, err := client.HIDUsage(name); err != nil {
				t.Errorf("Windows VK %#x: %v", vk, err)
			}
		}
	}
}

type consoleRequest struct {
	ID     int
	Method string
	Params map[string]any
}

func mockConsole(t *testing.T, serve func(net.Conn, consoleRequest)) ConsoleClient {
	t.Helper()
	return ConsoleClient{Endpoint: "test", dial: func(_ context.Context, endpoint string) (net.Conn, error) {
		if endpoint != "test" {
			return nil, fmt.Errorf("wrong endpoint %q", endpoint)
		}
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			var req consoleRequest
			line, err := bufio.NewReader(server).ReadBytes('\n')
			if err != nil || json.Unmarshal(line, &req) != nil || req.ID != 1 {
				t.Errorf("bad RPC request %q: %v", line, err)
				return
			}
			serve(server, req)
		}()
		return client, nil
	}}
}

func TestConsoleControlProtocol(t *testing.T) {
	received := make(chan consoleRequest, 12)
	client := mockConsole(t, func(conn net.Conn, req consoleRequest) {
		received <- req
		result := `{"ok":true}`
		switch req.Method {
		case "status":
			result = `{"state":"running","cpus":4,"memory_mib":8192,"elapsed_ms":32,"vm_exits":23,"forwards":[{"proto":"tcp","host":"localhost:22","guest":22}]}`
		case "display.info":
			result = `{"active":true,"width":1280,"height":720,"frame_count":42}`
		}
		fmt.Fprintf(conn, "{\"event\":\"ready\"}\n{\"id\":1,\"result\":%s}\n", result)
	})
	ctx := t.Context()
	info, err := client.DisplayInfo(ctx)
	if err != nil || !info.Active || info.Width != 1280 || info.Height != 720 || info.FrameCount != 42 {
		t.Fatal(info, err)
	}
	status, err := client.Status(ctx)
	if err != nil || status.State != "running" || status.CPUs != 4 || status.MemoryMiB != 8192 || status.ElapsedMS != 32 || status.VMExits != 23 || len(status.Forwards) != 1 || status.Forwards[0].Guest != 22 {
		t.Fatal(status, err)
	}
	if err := errors.Join(client.SendKey(ctx, 0xe3, true), client.SendKey(ctx, 0xe3, false), client.SendPointer(ctx, 32767, 0, 5, -1), client.Shutdown(ctx, "acpi"), client.Shutdown(ctx, "force"), client.Reboot(ctx)); err != nil {
		t.Fatal(err)
	}
	if client.Shutdown(ctx, "invalid") == nil {
		t.Fatal("invalid shutdown accepted")
	}
	want := []consoleRequest{
		{1, "display.info", nil}, {1, "status", nil},
		{1, "input.key", map[string]any{"code": float64(227), "pressed": true}},
		{1, "input.key", map[string]any{"code": float64(227), "pressed": false}},
		{1, "input.pointer", map[string]any{"x": float64(32767), "y": float64(0), "buttons": float64(5), "scroll": float64(-1)}},
		{1, "shutdown", map[string]any{"mode": "acpi"}}, {1, "shutdown", map[string]any{"mode": "force"}}, {1, "reboot", nil},
	}
	if len(received) != len(want) {
		t.Fatal(len(received))
	}
	for _, expected := range want {
		if got := <-received; !reflect.DeepEqual(got, expected) {
			t.Fatalf("received %#v, want %#v", got, expected)
		}
	}
}

func TestConsoleScreenshotExclusivePathAndCleanup(t *testing.T) {
	var frame bytes.Buffer
	if err := png.Encode(&frame, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, fail := range []bool{false, false, true} {
		paths := make(chan string, 1)
		client := mockConsole(t, func(conn net.Conn, req consoleRequest) {
			path, _ := req.Params["path"].(string)
			paths <- path
			if req.Method != "display.screenshot" || filepath.Ext(path) != ".png" || filepath.Dir(filepath.Dir(path)) != filepath.Clean(os.TempDir()) {
				t.Errorf("unexpected request %#v", req)
				return
			}
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := file.Write(frame.Bytes()); err != nil {
				t.Error(err)
			}
			if err := file.Close(); err != nil {
				t.Error(err)
			}
			if fail {
				fmt.Fprintln(conn, `{"id":1,"error":{"code":"E_NO_DISPLAY","message":"inactive"}}`)
			} else {
				fmt.Fprintln(conn, `{"id":1,"result":{"ok":true}}`)
			}
		})
		data, err := client.ScreenshotPNG(t.Context())
		if fail && (err == nil || !strings.Contains(err.Error(), "E_NO_DISPLAY")) || !fail && (err != nil || !bytes.Equal(data, frame.Bytes())) {
			t.Fatal(len(data), err)
		}
		path := <-paths
		if _, err := os.Stat(filepath.Dir(path)); seen[path] || !errors.Is(err, os.ErrNotExist) {
			t.Fatal("reused or leaked temporary screenshot", path, err)
		}
		seen[path] = true
	}
}

func TestConsoleLostKeyReplyCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	closed := make(chan struct{})
	client := mockConsole(t, func(conn net.Conn, req consoleRequest) {
		cancel()
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	})
	started := time.Now()
	if err := client.SendKey(ctx, 4, true); !errors.Is(err, context.Canceled) || time.Since(started) > time.Second {
		t.Fatal(err, time.Since(started))
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("stalled RPC remained connected")
	}
}

func TestConsoleChecksIdentityAfterDial(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	dialed := false
	client := ConsoleClient{dial: func(context.Context, string) (net.Conn, error) {
		dialed = true
		return a, nil
	}}
	replaced := errors.New("guest replaced")
	ctx := client.WithDialCheck(t.Context(), func() error {
		if !dialed {
			t.Fatal("expected post-dial check")
		}
		return replaced
	})
	if err := client.SendKey(ctx, 4, false); !errors.Is(err, replaced) {
		t.Fatal(err)
	}
	if n, err := b.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatal("wrote to a replacement guest", n, err)
	}
}
