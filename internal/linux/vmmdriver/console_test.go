package vmmdriver

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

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
