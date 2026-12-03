package qmp

import (
	"encoding/json"
	"testing"
)

type commandRecorder struct {
	command string
	args    any
	calls   int
}

func (r *commandRecorder) Execute(command string, args any) error {
	r.command = command
	r.args = args
	r.calls++
	return nil
}

func TestScreendumpDisplay(t *testing.T) {
	q := &commandRecorder{}
	format, err := ScreendumpDisplay(q, "frame.ppm", "gfx", 1)
	if err != nil || format != "ppm" || q.command != "screendump" {
		t.Fatalf("display dump returned %q, %v, command %q", format, err, q.command)
	}
	args := q.args.(map[string]any)
	if args["filename"] != "frame.ppm" || args["format"] != "ppm" || args["device"] != "gfx" || args["head"] != 1 {
		t.Fatalf("unexpected display dump arguments: %v", args)
	}
	if _, err := ScreendumpDisplay(q, "primary.ppm", "", 0); err != nil {
		t.Fatal(err)
	}
	args = q.args.(map[string]any)
	if len(args) != 2 {
		t.Fatalf("primary display dump should omit device and head: %v", args)
	}
	if _, err := ScreendumpDisplay(q, "invalid.ppm", "", 1); err == nil || q.calls != 2 {
		t.Fatalf("invalid display head reached QEMU: calls=%d err=%v", q.calls, err)
	}
}

func TestMouseButtonAtReportsPositionAndPressTogether(t *testing.T) {
	q := &commandRecorder{}
	if err := MouseButtonAt(q, 99, 0, 100, 50, "left", true); err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(q.args)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"events":[{"data":{"axis":"x","value":32767},"type":"abs"},{"data":{"axis":"y","value":0},"type":"abs"},{"data":{"button":"left","down":true},"type":"btn"}]}`
	if q.calls != 1 || q.command != "input-send-event" || string(args) != want {
		t.Fatalf("unexpected mouse press: calls=%d command=%q args=%s", q.calls, q.command, args)
	}
	if err := MouseButtonAt(q, 100, 0, 100, 50, "left", true); err == nil || q.calls != 1 {
		t.Fatalf("invalid position reached QEMU: calls=%d err=%v", q.calls, err)
	}
}

func TestQKeyCode(t *testing.T) {
	for vk, want := range map[uint32]string{
		'A': "a", '9': "9", 0x11: "meta_l", 0xA3: "meta_r", 0x5B: "ctrl", 0xA5: "alt_r",
		0x21: "pgup", 0x22: "pgdn", 0x60: "kp_0", 0x87: "f24", 0xDB: "bracket_left", 0xE7: "",
	} {
		if got := QKeyCode(vk); got != want {
			t.Errorf("QKeyCode(%#02x) = %q, want %q", vk, got, want)
		}
	}
}

func TestSendKey(t *testing.T) {
	q := &recorder{}
	if err := SendKey(q, "meta_l", false); err != nil {
		t.Fatal(err)
	}
	if len(q.events) != 1 || q.events[0] != "meta_l up" {
		t.Fatalf("unexpected key release: %v", q.events)
	}
}
