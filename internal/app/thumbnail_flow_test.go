package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

func TestThumbnailAfterColdBoot(t *testing.T) {
	const name = "cold-boot"
	const driverID = driver.BuiltinReimsMacOSDriverID
	t.Chdir(t.TempDir())
	vm := driver.VMInfo{Name: name, DriverID: driverID, Directory: ".", State: "stopped"}
	d := &appSecondDriver{id: driverID, vms: []driver.VMInfo{vm}}
	a := newDisplayTestApp(t, d)
	a.cfg.DataRoot = t.TempDir()
	pid := os.Getpid()
	a.lastVMs = []driver.VMListItem{{Name: name, DriverID: driverID, Dir: ".", State: "running", PID: &pid}}
	a.lastVMsAt = time.Now()
	t.Cleanup(func() { releaseVMThumbnail(name) })
	path := a.thumbPath(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("previous boot"), 0o600); err != nil {
		t.Fatal(err)
	}
	previousBoot := time.Unix(1, 0)
	if err := os.Chtimes(path, previousBoot, previousBoot); err != nil {
		t.Fatal(err)
	}
	frame := func() VMThumbnail {
		t.Helper()
		got, err := a.GetVMThumbnailWithDriver(driverID, name)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, state := range []string{"stopped", "starting", "running"} {
		d.vms[0].State = state
		if got := frame(); got != (VMThumbnail{}) {
			t.Fatalf("%s returned a frame before capture", state)
		}
	}
	mu := vmThumbLock(name)
	mu.Lock()
	busy := frame()
	mu.Unlock()
	if busy != (VMThumbnail{}) {
		t.Fatal("busy capture returned a frame")
	}

	ln, err := net.Listen("unix", "qmp.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serveFrame := func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		enc, dec := json.NewEncoder(conn), json.NewDecoder(conn)
		if err := enc.Encode(map[string]any{"QMP": struct{}{}}); err != nil {
			return
		}
		for {
			var req struct {
				Execute   string
				Arguments struct{ Filename string }
			}
			if err := dec.Decode(&req); err != nil {
				return
			}
			if req.Execute == "screendump" {
				if err := os.WriteFile(req.Arguments.Filename, []byte("P6\n1 1\n255\n\x00\x00\x00"), 0o600); err != nil {
					t.Error(err)
					return
				}
			}
			if err := enc.Encode(map[string]any{"return": struct{}{}}); err != nil {
				return
			}
		}
	}
	var fresh VMThumbnail
	for _, state := range []string{"running", "stopping"} {
		d.vms[0].State = state
		a.lastVMs[0].State = state
		go serveFrame()
		fresh = frame()
		if !fresh.Live || !strings.HasPrefix(fresh.DataURL, "data:image/jpeg;base64,/9j/") {
			t.Fatalf("%s: successful black screendump did not return a live JPEG", state)
		}
	}
	d.vms[0].State = "suspended"
	if got := frame(); got.Live || got.DataURL != fresh.DataURL {
		t.Fatal("suspended VM lost its saved frame")
	}

	t.Run("reuse current boot frame", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("process creation time is available on Windows")
		}
		if err := ln.Close(); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		want := VMThumbnail{DataURL: fresh.DataURL, CapturedAt: st.ModTime().UnixMilli()}
		for _, state := range []string{"running", "stopping"} {
			d.vms[0].State = state
			a.lastVMs[0].State = state
			if got := frame(); got != want {
				t.Fatalf("%s: QMP failure did not return the saved frame", state)
			}
		}
		d.vms[0].State = "running"
		a.lastVMs[0].State = "running"
		mu.Lock()
		busy := frame()
		mu.Unlock()
		if busy != want {
			t.Fatal("concurrent capture did not return the saved frame")
		}
		typing.mu.Lock()
		typing.busy[vmKey(name)] = true
		typing.mu.Unlock()
		t.Cleanup(func() {
			typing.mu.Lock()
			delete(typing.busy, vmKey(name))
			typing.mu.Unlock()
		})
		if got := frame(); got != want {
			t.Fatal("typing did not return the saved frame")
		}
	})
}

func TestReleaseVMThumbnailRemovesLock(t *testing.T) {
	const name = "thumbnail-release-test"
	t.Cleanup(func() { releaseVMThumbnail(name) })
	first := vmThumbLock(name)
	if got := vmThumbLock(name); got != first {
		t.Fatal("same VM should share a thumbnail lock")
	}
	releaseVMThumbnail(name)
	thumbLocks.mu.Lock()
	remaining := len(thumbLocks.locks)
	thumbLocks.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("thumbnail locks remain after release: %d", remaining)
	}
	if got := vmThumbLock(name); got == first {
		t.Fatal("released lock was reused")
	}
}

type testFullscreenClient struct {
	detail    reims.VMDetail
	vms       []reims.VMListItem
	listCalls [][]reims.VMListItem
	calls     []string
}

func (c *testFullscreenClient) Show(_ context.Context, name string) (reims.VMDetail, error) {
	c.calls = append(c.calls, "show "+name)
	return c.detail, nil
}

func (c *testFullscreenClient) List(context.Context) ([]reims.VMListItem, error) {
	idx := 0
	for _, call := range c.calls {
		if call == "list" {
			idx++
		}
	}
	c.calls = append(c.calls, "list")
	if len(c.listCalls) > 0 {
		if idx < len(c.listCalls) {
			return c.listCalls[idx], nil
		}
		return c.listCalls[len(c.listCalls)-1], nil
	}
	return c.vms, nil
}

func TestToggleVMFullscreenUsesLiveVMState(t *testing.T) {
	const name = "Tahoe"
	oldPID, livePID, zeroPID, invalidPID := 301, 542, 0, -1
	for _, tt := range []struct {
		name      string
		state     string
		vms       []reims.VMListItem
		listCalls [][]reims.VMListItem
		wantCalls []string
		target    uint32
	}{
		{"stopped at show", "stopped", []reims.VMListItem{{Name: name, State: "running", PID: &oldPID}}, nil, []string{"list", "show Tahoe"}, 0},
		{"stopped before first list", "running", []reims.VMListItem{{Name: name, State: "stopped", PID: &oldPID}}, nil, []string{"list"}, 0},
		{"missing from list", "running", []reims.VMListItem{{Name: "Other", State: "running", PID: &oldPID}}, nil, []string{"list"}, 0},
		{"missing PID", "running", []reims.VMListItem{{Name: name, State: "running"}}, nil, []string{"list"}, 0},
		{"zero PID", "running", []reims.VMListItem{{Name: name, State: "running", PID: &zeroPID}}, nil, []string{"list"}, 0},
		{"negative PID", "running", []reims.VMListItem{{Name: name, State: "running", PID: &invalidPID}}, nil, []string{"list"}, 0},
		{"restarted with different PID between show and list (e.g. switched to SVGA)", "running", nil, [][]reims.VMListItem{
			{{Name: name, State: "running", PID: &oldPID}},
			{{Name: name, State: "running", PID: &livePID}},
		}, []string{"list", "show Tahoe", "list"}, 0},
		{"live running VM with stable PID", "running", []reims.VMListItem{
			{Name: "Other", State: "running", PID: &oldPID}, {Name: name, State: "running", PID: &livePID},
		}, nil, []string{"list", "show Tahoe", "list"}, uint32(livePID)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &testFullscreenClient{detail: reims.VMDetail{State: tt.state, Graphics: "reims-vgpu"}, vms: tt.vms, listCalls: tt.listCalls}
			got, err := toggleVMFullscreen(context.Background(), name, i18n.EnUS, c, func(pid uint32) (bool, error) {
				if pid != tt.target || tt.target == 0 {
					t.Fatalf("toggled PID %d, want %d", pid, tt.target)
				}
				return true, nil
			})
			if !slices.Equal(c.calls, tt.wantCalls) {
				t.Fatalf("client calls = %v, want %v", c.calls, tt.wantCalls)
			}
			if tt.target == 0 {
				if got || err == nil || err.Error() != "VM Tahoe is not running [E_VM_NOT_RUNNING]" {
					t.Fatalf("toggle = (%v, %v), want a not-running error", got, err)
				}
			} else if !got || err != nil {
				t.Fatalf("toggle = (%v, %v), want (true, nil)", got, err)
			}
		})
	}
}

func TestToggleVMFullscreenLocalizesErrors(t *testing.T) {
	win32Error := errors.New("SetWindowPos: access denied")
	pid := 542
	for _, tt := range []struct {
		name      string
		detail    reims.VMDetail
		hostError error
		en, zh    string
	}{
		{"stopped", reims.VMDetail{State: "stopped"}, nil,
			"VM Tahoe is not running [E_VM_NOT_RUNNING]", "虚拟机 Tahoe 未运行 [E_VM_NOT_RUNNING]"},
		{"SVGA", reims.VMDetail{State: "running", Graphics: "vmware-svga"}, nil,
			"Press Ctrl+Alt+F in the QEMU window for Tahoe to toggle full screen [E_FULLSCREEN_VMWARE_SVGA]",
			"在 Tahoe 的 QEMU 窗口中按 Ctrl+Alt+F 切换全屏 [E_FULLSCREEN_VMWARE_SVGA]"},
		{"missing window", reims.VMDetail{State: "running", Graphics: "reims-vgpu"}, host.ErrDisplayWindowNotFound,
			"Couldn’t find the display window for Tahoe [E_VM_WINDOW_NOT_FOUND]", "找不到 Tahoe 的显示窗口 [E_VM_WINDOW_NOT_FOUND]"},
		{"Win32 failure", reims.VMDetail{State: "running", Graphics: "reims-vgpu"}, win32Error,
			"Couldn’t toggle full screen for Tahoe [E_FULLSCREEN_FAILED]", "无法切换 Tahoe 的全屏状态 [E_FULLSCREEN_FAILED]"},
	} {
		for loc, summary := range map[i18n.Locale]string{i18n.EnUS: tt.en, i18n.ZhCN: tt.zh} {
			t.Run(tt.name+"/"+string(loc), func(t *testing.T) {
				c := &testFullscreenClient{detail: tt.detail, vms: []reims.VMListItem{{Name: "Tahoe", State: "running", PID: &pid}}}
				got, err := toggleVMFullscreen(context.Background(), "Tahoe", loc, c, func(uint32) (bool, error) {
					if tt.hostError == nil {
						t.Fatal("toggled a stopped or SVGA VM")
					}
					return false, tt.hostError
				})
				want := summary
				if tt.hostError != nil {
					want += "\n[detail] " + tt.hostError.Error()
					if !errors.Is(err, tt.hostError) {
						t.Errorf("error lost original cause: %v", err)
					}
				}
				if got || err == nil || err.Error() != want {
					t.Fatalf("toggle = (%v, %v), want (false, %q)", got, err, want)
				}
			})
		}
	}
}
