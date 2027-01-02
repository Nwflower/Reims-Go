package arm64driver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

func TestMonitorHasNoPersistentSuspend(t *testing.T) {
	d := New(func() config.Config { return config.Config{} }, driver.ConsoleFrameImages{})
	if slices.Contains(d.Capabilities(), driver.CapSuspend) {
		t.Error("Monitor cannot persist a snapshot")
	}
	if _, ok := any(d).(driver.SnapshotDriver); !ok && driver.HasCapability(d.Capabilities(), driver.CapSnapshot) {
		t.Error("restore points are offered without an implementation")
	}
	if _, err := d.Suspend(t.Context(), driver.SuspendRequest{}); err == nil || !strings.Contains(err.Error(), "E_FYRUN_SUSPEND_UNSUPPORTED") {
		t.Errorf("unexpected suspend error: %v", err)
	}
}

func TestDriverCRUDAndInventory(t *testing.T) {
	dataRoot := t.TempDir()
	mediaDir := t.TempDir()
	writeFile := func(name string) string {
		p := filepath.Join(mediaDir, name)
		if err := os.WriteFile(p, []byte("fixture-data"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	disk := writeFile("disk.qcow2")
	fw := writeFile("AVPBooter.bin")
	aux := writeFile("vmapple-aux.img")

	drv := New(func() config.Config { return config.Config{DataRoot: dataRoot} }, driver.ConsoleFrameImages{})
	if drv.ID() != driver.BuiltinFyRunArm64DriverID {
		t.Fatalf("ID = %q", drv.ID())
	}
	if _, ok := driver.DriverServesConsole(drv); !ok {
		t.Fatal("expected DriverServesConsole to be true")
	}

	req := driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "tahoe-arm64",
		Options: map[string]any{
			"disk":          disk,
			"macos_version": "27.2.1",
			"firmware":      fw,
			"aux":           aux,
			"cpus":          4,
			"memory":        "8G",
			"resolution":    "1920x1080",
			"network":       true,
			"ssh_port":      2222,
			"audio":         true,
		},
	}
	if issues := drv.ValidateCreate(context.Background(), req); len(issues) != 0 {
		t.Fatalf("ValidateCreate unexpected issues: %+v", issues)
	}
	if err := drv.Create(context.Background(), req, nil, nil); err != nil {
		t.Fatalf("Create: %v", err)
	}

	list, err := drv.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("List = (%+v, %v), want 1 item", list, err)
	}
	vm := list[0]
	if vm.Name != "tahoe-arm64" || vm.State != "stopped" || vm.CPUs != 4 || vm.Memory != "8G" || vm.SSHPort != 2222 {
		t.Fatalf("unexpected VMInfo: %+v", vm)
	}
	if vm.GuestOS == nil || vm.GuestOS.Family != driver.GuestFamilyMacOS || vm.GuestOS.Arch != "arm64" || vm.GuestOS.Version != "27.2.1" {
		t.Fatalf("unexpected GuestOS: %+v", vm.GuestOS)
	}

	inv, err := Inventory(dataRoot)
	if err != nil || len(inv) != 1 || inv[0].Name != "tahoe-arm64" {
		t.Fatalf("Inventory = (%+v, %v)", inv, err)
	}

	if err := drv.Set(context.Background(), driver.SetRequest{
		Name: "tahoe-arm64",
		Changes: map[string]any{
			"cpus":       6,
			"memory":     "12G",
			"resolution": "2560x1440",
			"borderless": true,
		},
	}, nil, nil); err != nil {
		t.Fatalf("Set: %v", err)
	}
	updated, err := drv.Show(context.Background(), "tahoe-arm64")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if updated.CPUs != 6 || updated.Memory != "12G" || updated.DriverData["resolution"] != "2560x1440" || updated.DriverData["borderless"] != true {
		t.Fatalf("unexpected updated VMInfo: %+v", updated)
	}

	if err := drv.Delete(context.Background(), "tahoe-arm64", false, nil, nil); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	after, err := drv.List(context.Background())
	if err != nil || len(after) != 0 {
		t.Fatalf("List after delete = (%+v, %v)", after, err)
	}
}

func TestScaleTabletCoordAndButtons(t *testing.T) {
	if got := scaleTabletCoord(0, 1280); got != 0 {
		t.Fatalf("min = %d, want 0", got)
	}
	if got := scaleTabletCoord(1279, 1280); got != tabletAbsMax {
		t.Fatalf("max = %d, want %d", got, tabletAbsMax)
	}
	if got := pointerButtonMask("left"); got != 1 {
		t.Fatalf("left = %d", got)
	}
	if got := pointerButtonMask("right"); got != 2 {
		t.Fatalf("right = %d", got)
	}
	if got := pointerButtonMask("middle"); got != 4 {
		t.Fatalf("middle = %d", got)
	}
}

func TestConsoleViaClientRPC(t *testing.T) {
	type call struct {
		Method string
		Params map[string]any
	}
	var calls []call
	var samplePNG bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 8, 4))
	img.Set(0, 0, color.NRGBA{R: 255, A: 255})
	if err := png.Encode(&samplePNG, img); err != nil {
		t.Fatal(err)
	}

	dial := func(_ context.Context, _ string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			sc := bufio.NewScanner(serverConn)
			if !sc.Scan() {
				return
			}
			var req struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			calls = append(calls, call{Method: req.Method, Params: req.Params})
			var result any = map[string]any{"ok": true}
			switch req.Method {
			case "display.info":
				result = map[string]any{"width": 8, "height": 4, "active": true, "frame_count": 3}
			case "display.screenshot":
				if p, _ := req.Params["path"].(string); p != "" {
					// Like FyRun, publish only to a file that does not exist yet.
					if f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
						_, _ = f.Write(samplePNG.Bytes())
						_ = f.Close()
					}
				}
				result = map[string]any{"ok": true, "bytes": samplePNG.Len()}
			}
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
			_, _ = serverConn.Write(append(resp, '\n'))
		}()
		return clientConn, nil
	}

	client := (fyrun.ConsoleClient{Endpoint: "fake"}).WithDial(dial)
	shotPath := filepath.Join(t.TempDir(), "out.frame")
	if err := os.WriteFile(shotPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := screenshotViaClient(context.Background(), client, driver.ConsoleScreenshotRequest{
		Path:    shotPath,
		MaxEdge: 4,
	}, driver.ConsoleFrameImages{})
	if err != nil {
		t.Fatalf("screenshotViaClient: %v", err)
	}
	if res.Width != 4 || res.Height != 2 || res.SourceWidth != 8 || res.SourceHeight != 4 {
		t.Fatalf("unexpected screenshot result: %+v", res)
	}
	if err := pointerViaClient(context.Background(), client, &pointerState{}, driver.ConsolePointerRequest{
		Action: "click", X: 4, Y: 2, Width: 8, Height: 4, Button: "left",
	}); err != nil {
		t.Fatalf("pointerViaClient: %v", err)
	}
	if err := keyViaClient(context.Background(), client, driver.ConsoleKeyRequest{
		Key: "v", Modifiers: []string{"meta_l"},
	}); err != nil {
		t.Fatalf("keyViaClient: %v", err)
	}
	n, err := typeViaClient(context.Background(), client, "Ab!")
	if err != nil || n != 3 {
		t.Fatalf("typeViaClient = (%d, %v), want (3, nil)", n, err)
	}

	var keyEvents [][2]int
	for _, c := range calls {
		if c.Method == "input.key" {
			code := int(c.Params["code"].(float64))
			pressed := 0
			if c.Params["pressed"].(bool) {
				pressed = 1
			}
			keyEvents = append(keyEvents, [2]int{code, pressed})
		}
	}
	// meta_l(125)+v(47), then Shift(42)+a(30), b(48), Shift(42)+1(2)
	wantKeys := [][2]int{
		{125, 1}, {47, 1}, {47, 0}, {125, 0},
		{42, 1}, {30, 1}, {30, 0}, {42, 0},
		{48, 1}, {48, 0},
		{42, 1}, {2, 1}, {2, 0}, {42, 0},
	}
	if len(keyEvents) != len(wantKeys) {
		t.Fatalf("keyEvents len = %d, want %d: %v", len(keyEvents), len(wantKeys), keyEvents)
	}
	for i := range wantKeys {
		if keyEvents[i] != wantKeys[i] {
			t.Fatalf("keyEvents[%d] = %v, want %v", i, keyEvents[i], wantKeys[i])
		}
	}
}

func TestPointerKeepsPositionAndHeldButtons(t *testing.T) {
	var got [][4]int
	dial := func(context.Context, string) (net.Conn, error) {
		clientConn, serverConn := net.Pipe()
		go func() {
			defer serverConn.Close()
			line, err := bufio.NewReader(serverConn).ReadBytes('\n')
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Params struct{ X, Y, Buttons, Scroll int }
			}
			_ = json.Unmarshal(line, &req)
			got = append(got, [4]int{req.Params.X, req.Params.Y, req.Params.Buttons, req.Params.Scroll})
			resp, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{}})
			_, _ = serverConn.Write(append(resp, '\n'))
		}()
		return clientConn, nil
	}
	client := (fyrun.ConsoleClient{Endpoint: "fake"}).WithDial(dial)
	up, state := false, &pointerState{}
	for _, req := range []driver.ConsolePointerRequest{
		{Action: "move", X: 100, Y: 50, Width: 101, Height: 101},
		{Action: "click"},
		{Action: "button", Button: "left"},
		{Action: "move", X: 0, Y: 100, Width: 101, Height: 101},
		{Action: "button", Button: "left", Down: &up},
		{Action: "scroll", Delta: 2},
		{Action: "scroll", Delta: -1},
	} {
		if err := pointerViaClient(context.Background(), client, state, req); err != nil {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	const last, mid = tabletAbsMax, (50*tabletAbsMax + 50) / 100
	want := [][4]int{
		{last, mid, 0, 0},
		{last, mid, 1, 0}, {last, mid, 0, 0},
		{last, mid, 1, 0},
		{0, last, 1, 0},
		{0, last, 0, 0},
		{0, last, 0, -1}, {0, last, 0, -1},
		{0, last, 0, 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pointer events = %v, want %v", got, want)
	}
}

func TestConsolePointerProcessIdentityAndUnicodePreflight(t *testing.T) {
	d := &Driver{}
	st := fyrun.RuntimeState{Endpoint: "same", PID: 3, CreatedAt: 1}
	first := d.pointerState(st)
	first.x, first.buttons = 99, 1
	if d.pointerState(st) != first {
		t.Fatal("move state lost between calls")
	}
	st.CreatedAt++
	next := d.pointerState(st)
	if next == first || next.x != 0 || next.buttons != 0 {
		t.Fatal("reused stale tablet state")
	}
	client := fyrun.ConsoleClient{}.WithDial(func(context.Context, string) (net.Conn, error) { t.Fatal("sent partial text"); return nil, nil })
	if n, err := typeViaClient(t.Context(), client, "abc中文"); n != 0 || err == nil || !strings.Contains(err.Error(), "Pinyin") || strings.Contains(err.Error(), "中") {
		t.Fatalf("preflight: %d %v", n, err)
	}
}
