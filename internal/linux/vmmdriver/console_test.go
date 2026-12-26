package vmmdriver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestBuildBootArgsUEFIAndDisplayWindow(t *testing.T) {
	cfg := VMConfig{
		Name:      "alpine-gui",
		CPUs:      4,
		MemoryMiB: 2048,
		Boot: BootConfig{
			FirmwareCode: `C:\ovmf\OVMF_CODE_4M.fd`,
			FirmwareVars: `C:\ovmf\OVMF_VARS_4M.fd`,
		},
		Disks: []DiskConfig{{Path: `C:\iso\alpine.iso`, ReadOnly: true}},
		Net:   NetConfig{Enabled: true, SSHPort: 22},
		Display: &DisplayConfig{
			Enabled: true,
			Width:   1280,
			Height:  768,
			Window:  true,
		},
	}
	args := BuildBootArgs(cfg, `C:\vms\serial.log`)
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--firmware-code C:\\ovmf\\OVMF_CODE_4M.fd",
		"--firmware-vars C:\\ovmf\\OVMF_VARS_4M.fd",
		"--disk C:\\iso\\alpine.iso,ro",
		"--display 1280x768",
		"--window",
		"--window-title Reims - alpine-gui",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("BuildBootArgs missing %q in %v", want, args)
		}
	}
	if slices.Contains(args, "--kernel") {
		t.Fatalf("UEFI mode must not pass --kernel: %v", args)
	}
}

type mockConsoleLauncher struct {
	mu      sync.Mutex
	methods []string
}

func (m *mockConsoleLauncher) Launch(_ context.Context, _ string, _ []string) (Process, error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer outW.Close()
		defer errW.Close()
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":4242,"forwards":[]}`+"\n")
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var req struct {
				ID     uint64          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			m.mu.Lock()
			m.methods = append(m.methods, req.Method)
			m.mu.Unlock()
			switch req.Method {
			case "display.info":
				b, _ := json.Marshal(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"width": 1280, "height": 768, "active": true, "frame_count": 42},
				})
				_, _ = outW.Write(append(b, '\n'))
			case "display.screenshot":
				var p struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(req.Params, &p)
				_ = os.WriteFile(p.Path, []byte("PNGDATA"), 0o644)
				b, _ := json.Marshal(map[string]any{
					"id":     req.ID,
					"result": map[string]any{"ok": true, "path": p.Path, "bytes": 7},
				})
				_, _ = outW.Write(append(b, '\n'))
			case "input.pointer", "input.key":
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
				_, _ = outW.Write(append(b, '\n'))
			case "shutdown":
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
				_, _ = outW.Write(append(b, '\n'))
				return
			}
		}
	}()

	return &mockConsoleProc{inW: inW, outR: outR, errR: errR, done: done}, nil
}

type mockConsoleProc struct {
	inW  io.WriteCloser
	outR io.ReadCloser
	errR io.ReadCloser
	done chan struct{}
}

func (p *mockConsoleProc) Stdin() io.WriteCloser { return p.inW }
func (p *mockConsoleProc) Stdout() io.ReadCloser { return p.outR }
func (p *mockConsoleProc) Stderr() io.ReadCloser { return p.errR }
func (p *mockConsoleProc) PID() int              { return 4242 }
func (p *mockConsoleProc) Wait() (int, error)    { <-p.done; return 0, nil }
func (p *mockConsoleProc) Kill() error           { return p.inW.Close() }

func TestConsoleDriverScreenshotPointerKeyAndType(t *testing.T) {
	dataRoot := t.TempDir()
	fwCode := filepath.Join(dataRoot, "OVMF_CODE.fd")
	iso := filepath.Join(dataRoot, "alpine.iso")
	if err := os.WriteFile(fwCode, []byte("code"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(iso, []byte("iso"), 0o644); err != nil {
		t.Fatal(err)
	}

	mockL := &mockConsoleLauncher{}
	drv := Options{
		DataRoot: func() string { return dataRoot },
		Launcher: mockL,
	}.NewDriver()
	defer drv.Close()

	if cd, ok := driver.DriverServesConsole(drv); !ok || cd == nil {
		t.Fatalf("expected vmmdriver to satisfy DriverServesConsole")
	}

	ctx := context.Background()
	err := drv.Create(ctx, driver.CreateRequest{
		Name: "uefi-box",
		Options: map[string]any{
			"firmware_code":  fwCode,
			"disk":           iso,
			"disk_readonly":  true,
			"window_enabled": true,
		},
	}, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("Create UEFI VM: %v", err)
	}
	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.VMRef{DriverID: drv.ID(), Name: "uefi-box"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	shotPath := filepath.Join(dataRoot, "frame.png")
	shot, err := drv.ConsoleScreenshot(ctx, "uefi-box", driver.ConsoleScreenshotRequest{Path: shotPath})
	if err != nil {
		t.Fatalf("ConsoleScreenshot: %v", err)
	}
	if shot.Width != 1280 || shot.Height != 768 || shot.Format != "png" {
		t.Fatalf("unexpected screenshot result: %+v", shot)
	}

	if err := drv.ConsolePointer(ctx, "uefi-box", driver.ConsolePointerRequest{
		Action: "click", X: 640, Y: 384, Width: 1280, Height: 768, Button: "left",
	}); err != nil {
		t.Fatalf("ConsolePointer click: %v", err)
	}
	if err := drv.ConsoleKey(ctx, "uefi-box", driver.ConsoleKeyRequest{Key: "enter", Modifiers: []string{"ctrl"}}); err != nil {
		t.Fatalf("ConsoleKey: %v", err)
	}
	n, err := drv.ConsoleType(ctx, "uefi-box", "Hi!\n")
	if err != nil || n != 4 {
		t.Fatalf("ConsoleType = (%d, %v), want (4, nil)", n, err)
	}

	if err := drv.Stop(ctx, "uefi-box", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

type stubbornProc struct {
	inW     io.WriteCloser
	outR    io.ReadCloser
	errR    io.ReadCloser
	waitCh  chan struct{}
	killed  bool
	killErr error
	mu      sync.Mutex
}

func (p *stubbornProc) Stdin() io.WriteCloser { return p.inW }
func (p *stubbornProc) Stdout() io.ReadCloser { return p.outR }
func (p *stubbornProc) Stderr() io.ReadCloser { return p.errR }
func (p *stubbornProc) PID() int              { return 4242 }
func (p *stubbornProc) Wait() (int, error)    { <-p.waitCh; return 1, nil }
func (p *stubbornProc) Kill() error {
	p.mu.Lock()
	p.killed = true
	err := p.killErr
	p.mu.Unlock()
	return err
}

func TestControlClientBoundedWhenStdoutClosesButProcessLives(t *testing.T) {
	_, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	_ = outW.Close()
	_ = errW.Close()
	waitCh := make(chan struct{})
	defer close(waitCh)

	proc := &stubbornProc{inW: inW, outR: outR, errR: errR, waitCh: waitCh, killErr: errors.New("kill denied")}
	start := time.Now()
	_, _, err := StartControlClient(context.Background(), proc, nil, nil)
	if err == nil {
		t.Fatalf("expected error when stdout closes before ready")
	}
	if time.Since(start) > 8*time.Second {
		t.Fatalf("StartControlClient hung for %s", time.Since(start))
	}
}

func TestConsoleScreenshotRegionMaxEdgeAndPointerHeldButtons(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "raw.png")
	img := image.NewNRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			img.Set(x, y, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
		}
	}
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	w, h, sw, sh, err := transformScreenshotPNG(p, &driver.ConsoleRegion{X: 20, Y: 10, Width: 100, Height: 50}, 50)
	if err != nil {
		t.Fatalf("transformScreenshotPNG: %v", err)
	}
	if sw != 200 || sh != 100 || w != 50 || h != 25 {
		t.Fatalf("got (%d,%d) from (%d,%d), want (50,25) from (200,100)", w, h, sw, sh)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	done := make(chan struct{})
	var seenButtons []uint8
	var mu sync.Mutex
	go func() {
		defer close(done)
		defer outW.Close()
		defer errW.Close()
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":123,"forwards":[]}`+"\n")
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var req struct {
				ID     uint64 `json:"id"`
				Method string `json:"method"`
				Params struct {
					Buttons uint8 `json:"buttons"`
				} `json:"params"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if req.Method == "input.pointer" {
				mu.Lock()
				seenButtons = append(seenButtons, req.Params.Buttons)
				mu.Unlock()
			}
			b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
			_, _ = outW.Write(append(b, '\n'))
		}
	}()
	proc := &stubbornProc{inW: inW, outR: outR, errR: errR, waitCh: done}
	client, _, err := StartControlClient(context.Background(), proc, nil, nil)
	if err != nil {
		t.Fatalf("StartControlClient: %v", err)
	}
	defer func() { _ = inW.Close(); <-done }()

	down := true
	up := false
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{Action: "button", Button: "left", Down: &down, X: 10, Y: 10, Width: 100, Height: 100}); err != nil {
		t.Fatalf("button down: %v", err)
	}
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{Action: "move", X: 50, Y: 50, Width: 100, Height: 100}); err != nil {
		t.Fatalf("drag move: %v", err)
	}
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{Action: "button", Button: "left", Down: &up, X: 50, Y: 50, Width: 100, Height: 100}); err != nil {
		t.Fatalf("button up: %v", err)
	}
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{Action: "scroll", Horizontal: true, Delta: 1, X: 50, Y: 50, Width: 100, Height: 100}); err == nil {
		t.Fatalf("expected horizontal scroll to return unsupported error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenButtons) != 3 || seenButtons[0] != 1 || seenButtons[1] != 1 || seenButtons[2] != 0 {
		t.Fatalf("pointer buttons sequence = %v, want [1 1 0]", seenButtons)
	}
}

func TestConsolePointerRemembersLastMoveCoordsForButtonWithoutCoords(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	done := make(chan struct{})
	type ptrEv struct {
		X       uint32 `json:"x"`
		Y       uint32 `json:"y"`
		Buttons uint8  `json:"buttons"`
	}
	var seen []ptrEv
	var mu sync.Mutex
	go func() {
		defer close(done)
		defer outW.Close()
		defer errW.Close()
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":124,"forwards":[]}`+"\n")
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var req struct {
				ID     uint64 `json:"id"`
				Method string `json:"method"`
				Params ptrEv  `json:"params"`
			}
			_ = json.Unmarshal(sc.Bytes(), &req)
			if req.Method == "input.pointer" {
				mu.Lock()
				seen = append(seen, req.Params)
				mu.Unlock()
			}
			b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
			_, _ = outW.Write(append(b, '\n'))
		}
	}()
	proc := &stubbornProc{inW: inW, outR: outR, errR: errR, waitCh: done}
	client, _, err := StartControlClient(context.Background(), proc, nil, nil)
	if err != nil {
		t.Fatalf("StartControlClient: %v", err)
	}
	defer func() { _ = inW.Close(); <-done }()

	down := true
	up := false
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{
		Action: "move", X: 640, Y: 384, Width: 1280, Height: 768,
	}); err != nil {
		t.Fatalf("move: %v", err)
	}
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{
		Action: "button", Button: "left", Down: &down,
	}); err != nil {
		t.Fatalf("button down: %v", err)
	}
	if err := client.ConsolePointer(context.Background(), driver.ConsolePointerRequest{
		Action: "button", Button: "left", Down: &up,
	}); err != nil {
		t.Fatalf("button up: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Fatalf("got %d pointer events, want 3: %+v", len(seen), seen)
	}
	wantX := scaleCoord(640, 1280)
	wantY := scaleCoord(384, 768)
	for i, ev := range seen {
		if ev.X != wantX || ev.Y != wantY {
			t.Fatalf("event[%d] = (%d,%d), want (%d,%d)", i, ev.X, ev.Y, wantX, wantY)
		}
	}
	if seen[0].Buttons != 0 || seen[1].Buttons != 1 || seen[2].Buttons != 0 {
		t.Fatalf("buttons = [%d %d %d], want [0 1 0]", seen[0].Buttons, seen[1].Buttons, seen[2].Buttons)
	}
}
