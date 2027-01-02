package linuxhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
)

type testSeat struct {
	vt                    int
	log                   []int
	failSwitch, failInput bool
	store                 *journal.Store
}

func TestRebootNeverReplaysTransientHostActions(t *testing.T) {
	s, log := fixture(t)
	if s.Journal.BootGeneration <= 1 {
		t.Skip("unknown boot")
	}
	s.Journal.BootGeneration--
	s.Journal.Linux = &journal.LinuxRecovery{OriginalVT: 2, TargetVT: 7, Scopes: []journal.FrozenScope{{Path: editor}}}
	seat := &testSeat{vt: 3, store: s.Store}
	s.Probe, s.Controller = seat, seat
	if err := s.Restore(t.Context()); err != nil || s.Journal.HasPendingItems() || len(*log) > 0 || len(seat.log) > 0 {
		t.Fatalf("stale host actions: %v", err)
	}
}

func (p *testSeat) ActiveVT(context.Context) (int, error) { return p.vt, nil }
func (p *testSeat) VerifyDevices(context.Context) error {
	if p.failInput {
		return os.ErrPermission
	}
	return nil
}
func (p *testSeat) SwitchVT(_ context.Context, vt int) error {
	j, ok, err := p.store.Load()
	if err != nil || !ok || j.Linux.OriginalVT != 2 {
		return errors.New("switch without WAL")
	}
	p.log = append(p.log, vt)
	p.vt = vt
	if vt == 7 && p.failSwitch {
		return os.ErrPermission
	}
	return nil
}

func newSession(t *testing.T) *Session {
	j := journal.NewSessionJournal("linux")
	return &Session{Store: journal.NewStore(t.TempDir()), Journal: &j, Timeout: 100 * time.Millisecond}
}

func TestSeatRollbackAndWatchdogRestore(t *testing.T) {
	for _, fault := range []string{"switch", "authorization", "crash"} {
		s := newSession(t)
		seat := &testSeat{vt: 2, failSwitch: fault == "switch", failInput: fault == "authorization", store: s.Store}
		s.Probe, s.Controller = seat, seat
		err := s.SwitchToTargetVT(t.Context(), 7)
		if fault == "crash" {
			if err != nil {
				t.Fatal(err)
			}
			saved, ok, err := s.Store.Load()
			if err != nil || !ok || saved.Linux.OriginalVT != 2 || !saved.HasPendingItems() {
				t.Fatal("VT not journaled")
			}
			s = &Session{Store: s.Store, Journal: saved, Probe: seat, Controller: seat}
		} else if !errors.Is(err, os.ErrPermission) || seat.vt != 2 {
			t.Fatalf("no automatic rollback on %s: %v", fault, err)
		}
		for range 2 {
			if err = s.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(seat.log, []int{7, 2}) || s.Journal.HasPendingItems() {
			t.Fatalf("%s: %+v", fault, seat)
		}
	}
}

func TestExternalKiosk(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("WAYLAND_DISPLAY", "desktop")
	s := newSession(t)
	if _, err := s.ProbeCompositor(); !errors.Is(err, ErrNoCompositor) {
		t.Fatal(err)
	}
	client := WindowClient{Path: filepath.Join(dir, "window client"), Args: []string{"--display", "linux-dmabuf-v1"}, LinuxDMABufV1: true, NativeFullscreen: true, ExitHotkey: true}
	for _, name := range []string{"gamescope", "cage"} {
		path := filepath.Join(dir, name)
		exe := path
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		if err := os.WriteFile(exe, nil, 0700); err != nil {
			t.Fatal(err)
		}
		c, err := s.ProbeCompositor()
		if err != nil || c.Path != exe || c.License == "" {
			t.Fatalf("probe %+v: %v", c, err)
		}
		cmd, err := c.BuildKioskCommand(client, "Ctrl+F12")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"--backend", "drm", "--expose-wayland", "--force-windows-fullscreen"}
		if name == "cage" {
			want = []string{"-d", "-s"}
		}
		want = append(want, "--", client.Path, "--display", "linux-dmabuf-v1", "--native-fullscreen", "--exit-hotkey", "Ctrl+F12")
		if !slices.Equal(cmd.Args, want) || slices.Contains(cmd.Env, "WAYLAND_DISPLAY=desktop") {
			t.Fatalf("unexpected command %v", cmd.Args)
		}
		seat := &testSeat{vt: 2, store: s.Store}
		s.Probe, s.Controller = seat, seat
		exitErr := errors.New("client stopped")
		err = s.RunKiosk(t.Context(), 7, client, "Ctrl+F12", func(_ context.Context, got KioskCommand) error {
			if seat.vt != 7 || !slices.Equal(got.Args, want) {
				t.Fatal("wrong handoff")
			}
			return exitErr
		})
		if !errors.Is(err, exitErr) || seat.vt != 2 {
			t.Fatalf("kiosk rollback: %v", err)
		}
		unsupported := client
		unsupported.LinuxDMABufV1 = false
		if _, err = c.BuildKioskCommand(unsupported, "Ctrl+F12"); err == nil {
			t.Fatal("missing protocol accepted")
		}
	}
}

func TestThawBindsToRecordedDirectory(t *testing.T) {
	for _, fault := range []string{"gone", "reused", "permission", "io"} {
		t.Run(fault, func(t *testing.T) {
			s, log := fixture(t)
			if err := s.Freeze(t.Context(), roles, []string{editor}, 0); err != nil {
				t.Fatal(err)
			}
			saved, ok, err := s.Store.Load()
			if err != nil || !ok || len(saved.Linux.Scopes) != 1 || saved.Linux.Scopes[0].Inode == 0 {
				t.Fatal("scope identity missing from WAL")
			}
			s.Journal = saved
			dir := filepath.Join(s.CgroupRoot, editor)
			var wantErr error
			switch fault {
			case "gone", "reused":
				// Keep the old inode allocated to guarantee a distinct replacement.
				if err := os.Rename(dir, dir+".old"); err != nil {
					t.Fatal(err)
				}
				if fault == "reused" {
					if err := os.Rename(filepath.Join(s.CgroupRoot, previous), dir); err != nil {
						t.Fatal(err)
					}
					root, entry, err := s.openScope(saved.Linux.Protected, editor)
					if err != nil {
						t.Fatal(err)
					}
					root.Close()
					if entry.Inode == saved.Linux.Scopes[0].Inode {
						t.Fatal("inode was not replaced")
					}
				}
			case "permission", "io":
				wantErr = os.ErrPermission
				if fault == "io" {
					wantErr = errors.New("stat I/O error")
				}
				s.scopeID = func(*os.Root) (uint64, uint64, error) { return 0, 0, wantErr }
			}
			if err := s.Thaw(t.Context()); !errors.Is(err, wantErr) {
				t.Fatalf("thaw: %v", err)
			}
			saved, ok, err = s.Store.Load()
			if err != nil || !ok || saved.HasPendingItems() != (wantErr != nil) || len(*log) != 1 {
				t.Fatalf("unexpected WAL or writes: %v %v", err, *log)
			}
			if fault == "reused" {
				if frozen, err := freezeSetting(os.DirFS(dir)); err != nil || !frozen {
					t.Fatalf("replacement modified: %v", err)
				}
			}
			if wantErr != nil {
				s.scopeID = nil
				if err := s.Thaw(t.Context()); err != nil || s.Journal.HasPendingItems() || len(*log) != 2 {
					t.Fatalf("retry: %v %v", err, *log)
				}
			}
		})
	}
}

func TestThawRetainsOnlyFailedScopeForRetry(t *testing.T) {
	s, log := fixture(t)
	if err := s.Freeze(t.Context(), roles, []string{editor, browser}, 0); err != nil {
		t.Fatal(err)
	}
	write := s.write
	s.write = func(dir *os.Root, name, value string) error {
		if strings.HasSuffix(dir.Name(), "browser.scope") {
			return os.ErrPermission
		}
		return (&Session{}).writeControl(dir, name, value)
	}
	if err := os.WriteFile(filepath.Join(s.CgroupRoot, editor, "cgroup.events"), []byte("frozen 0"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Thaw(t.Context()); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	saved, ok, err := s.Store.Load()
	if err != nil || !ok || len(saved.Linux.Scopes) != 1 || saved.Linux.Scopes[0].Path != browser {
		t.Fatal("wrong pending scope")
	}
	s.Journal = saved
	s.write = write
	if err := s.Thaw(t.Context()); err != nil || saved.HasPendingItems() || len(*log) != 3 {
		t.Fatalf("retry: %v %v", err, *log)
	}
}

var roles = RecoveryPIDs{Supervisor: 1, Watchdog: 2, Compositor: 3, VMM: 4}

const (
	editor   = "/app.slice/editor.scope"
	browser  = "/app.slice/browser.scope"
	previous = "/app.slice/previous.scope"
)

func fixture(t *testing.T) (*Session, *[]string) {
	s := newSession(t)
	s.CgroupRoot = t.TempDir()
	s.readScope = func(pid int) (string, error) { return fmt.Sprintf("/native.slice/role%d.scope", pid), nil }
	makeGroup := func(p, state string) {
		dir := filepath.Join(s.CgroupRoot, p)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for f, v := range map[string]string{"cgroup.freeze": state, "cgroup.events": "populated 1\nfrozen " + state + "\n"} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(v), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 1; i <= 4; i++ {
		p, _ := s.readScope(i)
		makeGroup(p, "0")
	}
	makeGroup(editor, "0")
	makeGroup(browser, "0")
	makeGroup(previous, "1")
	var log []string
	s.write = func(dir *os.Root, name, value string) error {
		saved, ok, err := s.Store.Load()
		if err != nil || !ok || !saved.HasPendingItems() {
			t.Fatal("missing WAL before write")
		}
		entries := saved.Linux.Scopes
		if len(entries) == 0 || filepath.Base(entries[len(entries)-1].Path) != filepath.Base(dir.Name()) {
			t.Fatal("WAL order mismatch")
		}
		log = append(log, filepath.Base(dir.Name())+" "+name+" "+value)
		if name == "memory.reclaim" {
			return os.ErrPermission
		}
		if err := (&Session{}).writeControl(dir, name, value); err != nil {
			return err
		}
		return dir.WriteFile("cgroup.events", []byte("frozen "+value), 0600)
	}
	return s, &log
}

func TestUnsafeTargetsAndUnverifiedChain(t *testing.T) {
	s, log := fixture(t)
	for _, bad := range []string{"/app.slice", "/session.slice/app.slice/x.scope", "/app.slice/pipewire.scope", "/app.slice/bluez.scope", "/app.slice/d-bus.scope", "/app.slice/dbus.scope", "/app.slice/logind.scope", "/app.slice/../x.scope", "/app.slice/x.service", editor} {
		if err := s.Freeze(t.Context(), roles, []string{editor, bad}, 0); !errors.Is(err, reclaim.ErrUnsafeCgroupScope) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	missing := roles
	missing.Watchdog = 0
	if s.Freeze(t.Context(), missing, []string{editor}, 0) == nil {
		t.Fatal("missing watchdog accepted")
	}
	p, _ := s.readScope(3)
	for _, events := range []string{"frozen 1", "populated 1", "frozen 0\nfrozen 1", "frozen 2"} {
		if err := os.WriteFile(filepath.Join(s.CgroupRoot, p, "cgroup.events"), []byte(events), 0600); err != nil {
			t.Fatal(err)
		}
		if s.Freeze(t.Context(), roles, []string{editor}, 0) == nil {
			t.Fatalf("unsafe events %q", events)
		}
	}
	s.readScope = func(int) (string, error) { return editor, nil }
	if s.Freeze(t.Context(), roles, []string{editor}, 0) == nil || len(*log) != 0 {
		t.Fatalf("unsafe write %v", *log)
	}
}

func TestFreezeDurableReverseRecovery(t *testing.T) {
	s, log := fixture(t)
	if err := s.Freeze(t.Context(), roles, []string{editor, previous, browser}, 1024); err != nil {
		t.Fatal(err)
	}
	j, ok, err := s.Store.Load()
	if err != nil || !ok || len(j.Linux.Scopes) != 3 || !j.Linux.Scopes[1].WasFrozen {
		t.Fatalf("missing durable state %v", err)
	}
	wd := Session{Journal: j, Store: s.Store, CgroupRoot: s.CgroupRoot, write: s.write}
	for range 2 {
		if err := wd.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"editor.scope cgroup.freeze 1", "editor.scope memory.reclaim 1024", "browser.scope cgroup.freeze 1", "browser.scope memory.reclaim 1024", "browser.scope cgroup.freeze 0", "editor.scope cgroup.freeze 0"}
	if !slices.Equal(*log, want) || j.HasPendingItems() {
		t.Fatalf("writes=%v", *log)
	}
}

func TestFreezeTimeoutRollsBackEntirePrefix(t *testing.T) {
	s, log := fixture(t)
	write := s.write
	s.write = func(dir *os.Root, name, value string) error {
		if err := write(dir, name, value); err != nil {
			return err
		}
		if strings.HasSuffix(dir.Name(), "browser.scope") && value == "1" {
			return dir.WriteFile("cgroup.events", []byte("frozen 0"), 0600)
		}
		return nil
	}
	err := s.Freeze(t.Context(), roles, []string{editor, browser}, 0)
	if !errors.Is(err, context.DeadlineExceeded) || s.Journal.HasPendingItems() || len(*log) != 4 || (*log)[3] != "editor.scope cgroup.freeze 0" {
		t.Fatalf("err=%v log=%v", err, *log)
	}
}
