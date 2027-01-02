package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/internal/service/guestlink"
)

// Switching the Guest Tools plugin off must stop the bridge for real: feature
// calls get an error instead of quietly starting a new server.
func TestGuestToolsBridgeFollowsPluginSwitch(t *testing.T) {
	dataRoot := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: dataRoot, HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	cfg := config.Default()
	cfg.DataRoot = dataRoot
	cfg.Locale = i18n.EnUS
	a := &App{cfg: cfg, pluginGeneration: pluginGeneration{pluginMgr: mgr}}

	err = mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{Schema: 1, ID: builtin.IDGuestTools, Version: "0.0.0"},
		Source:   plugin.SourceBuiltin,
		Trust:    plugin.TrustOfficial,
		Desired:  false,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			srv := guesttools.NewTransportServer(nil)
			if _, err := srv.Start(-1); err != nil {
				return err
			}
			sc.Provide(builtin.ServiceGuestToolsTransport, "1.0.0", srv)
			sc.OnDispose(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = srv.Close(ctx)
			})
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())

	if _, _, err := a.ensureGuestToolsBridge(); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Fatalf("plugin off: want a turned-off error, got %v", err)
	}
	if a.guestTools != nil {
		t.Fatal("plugin off: a feature call started the Guest Tools server")
	}

	if err := mgr.Registry().SetDesired(context.Background(), builtin.IDGuestTools, true); err != nil {
		t.Fatal(err)
	}
	srv, port, err := a.ensureGuestToolsBridge()
	if err != nil || srv == nil || port <= 0 {
		t.Fatalf("plugin on: want the plugin's server, got srv=%v port=%d err=%v", srv, port, err)
	}

	if err := mgr.Registry().SetDesired(context.Background(), builtin.IDGuestTools, false); err != nil {
		t.Fatal(err)
	}
	if a.guestToolsEnabled() {
		t.Fatal("plugin switched back off: Guest Tools still reported as available")
	}
}

func TestClipboardSettingsApplyGloballyFromPluginConfig(t *testing.T) {
	srv := guesttools.NewTransportServer(nil)
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	a := &App{cfg: cfg, guestTools: srv}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:          cfg.DataRoot,
		HostVersion:       "0.0.0",
		OnSettingsChanged: a.onPluginSettingsChanged,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr

	err = builtin.RegisterAll(mgr.Registry(), builtin.HostCallbacks{
		EnsureGuestTools: func() (*guesttools.Server, int, error) { return srv, 1, nil },
	}, func(id string, _ bool) bool { return id == builtin.IDGuestTools || id == builtin.IDClipboard })
	if err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(context.Background())
	if !mgr.Registry().IsActive(builtin.IDClipboard) {
		t.Fatal("clipboard plugin did not activate")
	}

	info, ok := mgr.Registry().Info(builtin.IDClipboard)
	if !ok || info.Settings == nil {
		t.Fatal("clipboard plugin missing settings schema")
	}
	if info.Settings.Scope != "app" {
		t.Fatalf("clipboard schema scope = %q, want app", info.Settings.Scope)
	}
	for key, prop := range info.Settings.Properties {
		if prop.Scope != "app" {
			t.Fatalf("clipboard setting %q scope = %q, want app", key, prop.Scope)
		}
	}

	vm := driver.NewVMRef("", "mac").Key()
	peer := driver.NewVMRef("", "peer").Key()
	set := func(vmKey string, vals map[string]any) {
		t.Helper()
		if err := a.SetPluginSettings(builtin.IDClipboard, vmKey, vals); err != nil {
			t.Fatal(err)
		}
	}

	// Stale per-VM entries saved before moving clipboard settings to plugin scope
	// must not override the plugin-level configuration.
	set(vm, map[string]any{"enabled": false, "direction": "guest-to-host", "max_file_mb": 256})
	set("", map[string]any{
		"enabled":      true,
		"direction":    "host-to-guest",
		"sync_images":  false,
		"max_image_mb": 8,
		"sync_files":   false,
		"max_file_mb":  64,
	})
	for _, target := range []string{vm, peer} {
		policy := srv.EffectiveClipboardPolicy(target)
		if !policy.Enabled || policy.Direction != guesttools.ClipboardHostToGuest ||
			policy.SyncImages || policy.MaxImageBytes != 8<<20 ||
			policy.SyncFiles || policy.MaxFileBytes != 64<<20 {
			t.Fatalf("VM %q policy did not match plugin config: %+v", target, policy)
		}
	}

	set("", map[string]any{"enabled": false, "sync_files": true, "max_file_mb": 32})
	if policy := srv.EffectiveClipboardPolicy(vm); policy.Enabled || !policy.SyncFiles || policy.MaxFileBytes != 32<<20 {
		t.Fatalf("updated plugin config did not apply immediately: %+v", policy)
	}
}

func TestClipboardStagingFollowsWritableDataRoot(t *testing.T) {
	cfg := config.Default()
	cfg.DataRoot = t.TempDir()
	srv := guesttools.NewServer(&guesttools.OSClipboard{})
	a := &App{cfg: cfg, needsSetup: true, guestTools: srv}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Close(ctx)
	}()
	_, port, _, err := a.startGuestToolsServer()
	if err != nil {
		t.Fatal(err)
	}
	const token = "clipboard-setup-transition-token"
	port, err = srv.ActivateVM(guesttools.VMConfig{VMName: "mac", Token: token})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second}
	postInvalidArchive := func(want int) {
		t.Helper()
		// Invalid archives reach staging validation without mutating the host clipboard.
		address := fmt.Sprintf("http://127.0.0.1:%d/v1/clipboard", port)
		req, err := http.NewRequest(http.MethodPost, address, strings.NewReader("invalid archive"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/x-tar")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("POST clipboard archive returned %d, want %d", resp.StatusCode, want)
		}
	}
	updateRoot := func(dir string, readOnly bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.cfg.DataRoot = dir
		a.needsSetup = false
		a.root.ReadOnly = readOnly
		a.syncClipboardStagingLocked()
	}

	postInvalidArchive(http.StatusServiceUnavailable)
	if entries := dirEntries(t, cfg.DataRoot); len(entries) != 0 {
		t.Fatalf("staging used suggested data folder: %v", entries)
	}
	for i := 0; i < 2; i++ {
		dir := t.TempDir()
		updateRoot(dir, false)
		postInvalidArchive(http.StatusBadRequest)
		if info, err := os.Stat(filepath.Join(dir, "tmp", "clip-files")); err != nil || !info.IsDir() {
			t.Fatalf("writable root %q was not used for staging: %v", dir, err)
		}
	}
	updateRoot(cfg.DataRoot, true)
	postInvalidArchive(http.StatusServiceUnavailable)
}

// An unrelated persisted value can pause the real state writer after the
// provisional marker is durable, without inserting hooks into production.
type guestChoiceWriteProbe func() ([]byte, error)

func (p guestChoiceWriteProbe) MarshalJSON() ([]byte, error) { return p() }

func checkGuestChoiceFailures(t *testing.T, a *App, vm reims.VMDetail, active guesttools.VMConfig, writeChoice func(string) error) guesttools.VMConfig {
	t.Helper()
	root := captureGuestRoot(a).path
	mgr := a.currentPlugins().pluginMgr
	s := a.currentGuestToolsServer()
	path := filepath.Join(vm.Directory, guesttools.ConfigFileName)
	duringRollback := func(t *testing.T, whilePending func()) {
		t.Helper()
		entered, release := make(chan struct{}), make(chan struct{})
		writeErr := errors.New("fail state encoding")
		probe := guestChoiceWriteProbe(func() ([]byte, error) {
			if !builtin.GuestRotationPending(root, vm.Name) {
				return []byte("true"), nil
			}
			close(entered)
			select {
			case <-release:
				return nil, writeErr
			case <-time.After(5 * time.Second):
				return nil, errors.New("refresh blocked on settings transaction")
			}
		})
		install := func(value any) {
			t.Helper()
			if err := mgr.SetSettings("test.guestlink", "", map[string]any{"probe": value}); err != nil {
				t.Fatal(err)
			}
		}
		// The manager compares the stored value with its prior snapshot.
		install(&probe)
		defer install(true)
		done := make(chan error, 1)
		go func() { done <- writeChoice("false") }()
		select {
		case <-entered:
		case err := <-done:
			t.Fatal("provisional write not observed", err)
		case <-time.After(5 * time.Second):
			t.Fatal("state writer did not start")
		}
		whilePending()
		close(release)
		select {
		case err := <-done:
			if !errors.Is(err, writeErr) || errors.Is(err, builtin.ErrGuestRevocationPending) || builtin.GuestRotationPending(root, vm.Name) {
				t.Fatal("disable did not roll back", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("settings rollback deadlocked")
		}
	}
	t.Run("refresh ignores provisional disable during rollback", func(t *testing.T) {
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		gen := s.RegistrationGen(vm.Name)
		life, _ := s.Instance(vm.Name)
		detail := vm
		detail.State = "running"
		duringRollback(t, func() {
			a.populateGuestToolsDetail(captureGuestRoot(a), &detail, 0)
			a.registerSavedGuestToolsConfig(captureGuestRoot(a), s, active.Port, vm.Name, vm.Directory, 0)
		})
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) || !s.Effective(active) || gen != s.RegistrationGen(vm.Name) || life.Err() != nil || s.Port() != active.Port {
			t.Fatal("rollback damaged saved credentials or live instance", err)
		}
		a.populateGuestToolsDetail(captureGuestRoot(a), &detail, 0)
		if gen == s.RegistrationGen(vm.Name) || !s.Effective(active) {
			t.Fatal("refresh not resumed after rollback")
		}
	})
	t.Run("cold start waits for disable rollback", func(t *testing.T) {
		s.UnregisterVM(vm.Name)
		before, ok := guesttools.ReadVMConfig(vm.Directory)
		if !ok || !before.IntegrationAllowed() || before.Token == "" || s.HasVM(vm.Name) {
			t.Fatal("expected a stopped VM with saved credentials")
		}
		started, done := make(chan struct{}), make(chan error, 1)
		duringRollback(t, func() {
			go func() {
				close(started)
				_, err := a.loadAndRegisterGuestTools(s, before.Port, vm.Directory, vm.Name, 0)
				done <- err
			}()
			<-started
			select {
			case err := <-done:
				t.Errorf("cold start consumed a provisional setting: %v", err)
				done <- err
			case <-time.After(100 * time.Millisecond):
			}
			state := guestState(a, vm.Name)
			if state.TryLock() {
				state.Unlock()
			} else {
				t.Error("cold start held the VM lock while waiting on settings")
			}
		})
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("cold start did not resume")
		}
		// Only the running instance changes on a successful cold start.
		before.InstanceGen++
		active, ok = guesttools.ReadVMConfig(vm.Directory)
		if !ok || !reflect.DeepEqual(active, before) || !s.Effective(active) {
			t.Fatal("cold start changed the saved policy or credentials")
		}
	})
	t.Run("uncertain disable retires live instance", func(t *testing.T) {
		statePath := mgr.Layout().StatePath()
		if err := os.Rename(statePath, statePath+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(statePath, 0700); err != nil {
			t.Fatal(err)
		}
		life, _ := s.Instance(vm.Name)
		port := s.Port()
		if life == nil || port == 0 {
			t.Fatal("missing live fixture")
		}
		err := writeChoice("false")
		if !errors.Is(err, builtin.ErrGuestRevocationPending) || !builtin.GuestRotationPending(root, vm.Name) ||
			s.HasVM(vm.Name) || life.Err() == nil || s.Port() != 0 {
			t.Fatal("unconfirmed disable left active service", err)
		}
		if conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			conn.Close()
			t.Fatal("retired listener accepted connection")
		}
		if err := os.Remove(statePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(statePath+".saved", statePath); err != nil {
			t.Fatal(err)
		}
		prev := active
		if err := writeChoice("true"); err != nil {
			t.Fatal(err)
		}
		active, _ = guesttools.ReadVMConfig(vm.Directory)
		if active.Token == prev.Token || s.Effective(prev) || !s.Effective(active) {
			t.Fatal("unconfirmed disable reused old credential")
		}
	})
	return active
}

func TestGuestToolsSettingsRevokeAndReload(t *testing.T) {
	root := t.TempDir()
	vm := folderTestVM(t, root)
	a := &App{cfg: &config.Config{DataRoot: root}}
	var beforeApply func() bool
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.0.0", OnSettingsChanged: func(id, key string) {
		if beforeApply != nil {
			hook := beforeApply
			beforeApply = nil
			if !hook() {
				return
			}
		}
		a.onPluginSettingsChanged(id, key)
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a.pluginMgr = mgr
	reg := mgr.Registry()
	drv := &resumeGuestToolsDriver{appSecondDriver: &appSecondDriver{id: driver.BuiltinReimsMacOSDriverID, vms: []driver.VMInfo{{Name: vm.Name, DriverID: driver.BuiltinReimsMacOSDriverID, Directory: vm.Directory, State: "running"}}}}
	if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: "test.guestlink", Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, sc *plugin.Scope) error { reg.RegisterGuestDriver(sc, drv.id, drv); return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := builtin.RegisterAll(reg, builtin.HostCallbacks{EnsureGuestTools: func() (*guesttools.Server, int, error) {
		s, p, _, err := a.startGuestToolsServer()
		return s, p, err
	}, StopGuestTools: a.stopGuestTools}, func(id string, _ bool) bool { return id == builtin.IDGuestTools }); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	a.lifecycleSvc = lifecycle.New(reg, driver.NewRouter(reg, nil), nil)
	s := a.guestTools
	if s == nil || s.Port() != 0 {
		t.Fatal("activation opened listener")
	}
	set := func(on bool) guesttools.VMConfig {
		t.Helper()
		if err := a.SetPluginSettings(builtin.IDGuestTools, vmKey(vm.Name), map[string]any{builtin.IntegrationSetting: fmt.Sprint(on)}); err != nil {
			t.Fatal(err)
		}
		cfg, ok := guesttools.ReadVMConfig(vm.Directory)
		if !ok || cfg.IntegrationAllowed() != on || s.HasVM(vm.Name) != on {
			t.Fatalf("setting %t not applied: %v", on, a.obs.recentLogs)
		}
		return cfg
	}
	for _, update := range []func() error{
		func() error { _, err := a.SetVMTimezone("", vm.Name, "off"); return err },
		func() error { _, err := a.SetVMDriveShareSettings(vm.Name, true, nil); return err },
		func() error { return a.SetGuestToolsHostDNS(vm.Name, true) },
	} {
		if err := update(); err != nil {
			t.Fatal(err)
		}
		c, ok := guesttools.ReadVMConfig(vm.Directory)
		if !ok || c.IntegrationAllowed() || c.Token != "" || s.Port() != 0 {
			t.Fatal("preference opted a fresh VM into integration")
		}
	}
	if c, _ := guesttools.ReadVMConfig(vm.Directory); !c.DriveSharingEnabled || !c.HostDNSEnabled || c.GuestTimezone != "off" {
		t.Fatal("preferences lost")
	}
	t.Run("bare name read and canonical precedence", func(t *testing.T) {
		check := func(want string) {
			t.Helper()
			for _, key := range []string{vm.Name, vmKey(vm.Name)} {
				single := a.GetPluginSettings(builtin.IDGuestTools, key)
				all := a.GetVMPluginSettings(key)
				if single[builtin.IntegrationSetting] != want || all[builtin.IDGuestTools][builtin.IntegrationSetting] != want {
					t.Fatalf("settings mismatch for %q, want %s", key, want)
				}
			}
		}
		if err := mgr.SetSettings(builtin.IDGuestTools, vm.Name, map[string]any{builtin.IntegrationSetting: "true"}); err != nil {
			t.Fatal(err)
		}
		check("true")
		if err := a.SetPluginSettings(builtin.IDGuestTools, vm.Name, map[string]any{builtin.IntegrationSetting: "false"}); err != nil {
			t.Fatal(err)
		}
		check("false")
		if s.HasVM(vm.Name) {
			t.Fatal("bare disable did not revoke")
		}
	})
	first := set(true)
	t.Run("invalid disable preserves live choice", func(t *testing.T) {
		err := a.SetPluginSettings(builtin.IDGuestTools, vm.Name, map[string]any{builtin.IntegrationSetting: "false", "unknown_field": true})
		if err == nil || builtin.GuestRotationPending(root, vm.Name) || !s.Effective(first) || a.GetPluginSettings(builtin.IDGuestTools, vm.Name)[builtin.IntegrationSetting] != "true" {
			t.Fatal("rejected setting changed integration state", err)
		}
	})
	if err := a.SetPluginSettings(builtin.IDGuestTools, vmKey(vm.Name), map[string]any{builtin.IntegrationSetting: "inherit"}); err != nil {
		t.Fatal(err)
	}
	if !s.Effective(first) {
		t.Fatal("inherit changed the active VM")
	}
	off := set(false)
	a.registerSavedGuestToolsConfig(captureGuestRoot(a), s, first.Port, vm.Name, vm.Directory, 0, "bridge")
	if off.Token != "" || off.PolicyGen <= first.PolicyGen || s.HasVM(vm.Name) || s.Port() != 0 {
		t.Fatal("disabled VM restored")
	}
	if err := a.buildGuestToolsImage(vm.Name, vm.Directory); err == nil {
		t.Fatal("disabled image built")
	}
	second := set(true)
	if second.Token == first.Token || second.InstanceGen <= first.InstanceGen {
		t.Fatal("credential reused")
	}
	// Simulate a VM-local write failure while the manager can still persist its policy.
	path := filepath.Join(vm.Directory, guesttools.ConfigFileName)
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := a.SetPluginSettings(builtin.IDGuestTools, vmKey(vm.Name), map[string]any{builtin.IntegrationSetting: "false"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	fallback := &App{cfg: &config.Config{DataRoot: root}}
	if choice := guestChoice(fallback, vm.Name); choice == nil || *choice || s.HasVM(vm.Name) {
		t.Fatal("failed local write lost durable denial")
	}
	old := second
	second = set(true)
	if old.Token == second.Token || second.PolicyGen <= old.PolicyGen || s.Effective(old) || !s.Effective(second) {
		t.Fatal("direct re-enable reused a revoked credential")
	}
	if again := set(true); again.Token != second.Token || again.PolicyGen != second.PolicyGen {
		t.Fatal("refresh rotated the active credential")
	}
	writeChoice := func(value string) error {
		return a.SetPluginSettings(builtin.IDGuestTools, vmKey(vm.Name), map[string]any{builtin.IntegrationSetting: value})
	}
	second = checkGuestChoiceFailures(t, a, vm, second, writeChoice)
	t.Run("crash after settings commit", func(t *testing.T) {
		beforeApply = func() bool { return false }
		if err := writeChoice("false"); err != nil {
			t.Fatal(err)
		}
		s.UnregisterVM(vm.Name)
		reloaded, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.0.0"})
		if err != nil {
			t.Fatal(err)
		}
		defer reloaded.Close()
		if val := builtin.SavedGuestChoice(reloaded, root, vm.Name); val == nil || *val || !builtin.GuestRotationPending(root, vm.Name) {
			t.Fatal("disable committed without durable rotation")
		}
		prev := second
		second = set(true)
		if second.Token == prev.Token || second.PolicyGen <= prev.PolicyGen {
			t.Fatal("old credential returned after interrupted disable")
		}
	})
	t.Run("concurrent disable and enable", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		beforeApply = func() bool { close(entered); <-release; return true }
		done := make(chan error, 2)
		go func() { done <- writeChoice("false") }()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("closing callback not reached")
		}
		lock := &guestState(a, vm.Name).choiceMu
		if lock.TryLock() {
			lock.Unlock()
			t.Error("choice lock released before callback")
		}
		if !builtin.GuestRotationPending(root, vm.Name) {
			t.Error("callback preceded revocation record")
		}
		go func() { done <- writeChoice("true") }()
		close(release)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		prev := second
		second, _ = guesttools.ReadVMConfig(vm.Directory)
		if !s.Effective(second) || prev.Token == second.Token || second.PolicyGen <= prev.PolicyGen {
			t.Fatal("intermediate disable was lost")
		}
	})
	t.Run("suspend fences first registration", func(t *testing.T) {
		for _, fail := range []bool{true, false} {
			s.UnregisterVM(vm.Name)
			vm.State = "running"
			initial := captureGuestRoot(a)
			drv.suspendErr = nil
			if fail {
				drv.suspendErr = fmt.Errorf("suspend failed")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			drv.onSuspend = func() { close(entered); <-release }
			done := make(chan error, 1)
			go func() { done <- a.SuspendVM(drv.id, vm.Name) }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatal("suspend never reached driver", err)
			case <-time.After(3 * time.Second):
				t.Fatal("suspend not started")
			}
			a.registerSavedGuestToolsConfig(initial, s, second.Port, vm.Name, vm.Directory, 0)
			a.populateGuestToolsDetail(captureGuestRoot(a), &vm, 0)
			if s.HasVM(vm.Name) || s.Port() != 0 {
				t.Error("first registration escaped during suspend")
			}
			close(release)
			if err := <-done; (err != nil) != fail {
				t.Fatal("suspend outcome", err)
			}
			if s.HasVM(vm.Name) || s.Port() != 0 {
				t.Fatal("registration leaked after suspend")
			}
			a.registerSavedGuestToolsConfig(initial, s, second.Port, vm.Name, vm.Directory, 0)
			if s.HasVM(vm.Name) != fail {
				t.Fatal("wrong admission after suspend", fail)
			}
			if !fail {
				a.registerSavedGuestToolsConfig(captureGuestRoot(a), s, second.Port, vm.Name, vm.Directory, 0)
			}
			if !s.HasVM(vm.Name) {
				t.Fatal("fresh registration blocked")
			}
		}
	})
	t.Run("suspend refresh and stale running sample", func(t *testing.T) {
		sampled := captureGuestRoot(a)
		vm.State = "running"
		life, _ := s.Instance(vm.Name)
		drv.onSuspend = func() {
			gen := s.RegistrationGen(vm.Name)
			a.populateGuestToolsDetail(sampled, &vm, 0)
			if s.RegistrationGen(vm.Name) == gen || life.Err() != nil {
				t.Fatal("detail did not refresh same instance")
			}
		}
		if err := a.SuspendVM(drv.id, vm.Name); err != nil {
			t.Fatal(err)
		}
		if life.Err() == nil || s.HasVM(vm.Name) || s.Port() != 0 {
			t.Fatal("suspend left refreshed instance alive")
		}
		a.registerSavedGuestToolsConfig(sampled, s, second.Port, vm.Name, vm.Directory, 0)
		a.populateGuestToolsDetail(sampled, &vm, 0)
		if s.HasVM(vm.Name) || s.Port() != 0 {
			t.Fatal("delayed running observation reactivated transport")
		}
		a.registerSavedGuestToolsConfig(captureGuestRoot(a), s, second.Port, vm.Name, vm.Directory, 0)
		if !s.HasVM(vm.Name) {
			t.Fatal("new running sample incorrectly rejected")
		}
	})
	for _, on := range []bool{false, true} {
		if err := reg.SetDesired(t.Context(), builtin.IDGuestTools, on); err != nil {
			t.Fatal(err)
		}
	}
	if s.Port() != 0 || s.HasVM(vm.Name) || a.guestTools == s || a.guestTools.Port() != 0 {
		t.Fatal("reload leaked old bridge")
	}
	if _, err := s.ActivateVM(second); err == nil {
		t.Fatal("late publication after retirement")
	}
}

func TestGuestToolsFallbackDeclinesUnobservableRestore(t *testing.T) {
	root := t.TempDir()
	vm := folderTestVM(t, root)
	a := &App{cfg: &config.Config{DataRoot: root}}
	s, port, err := a.ensureGuestToolsBridge()
	if err != nil {
		t.Fatal(err)
	}
	defer a.stopGuestTools()
	if _, err := guesttools.LoadOrCreateVMConfig(vm.Directory, vm.Name, "", port); err != nil {
		t.Fatal(err)
	}
	a.registerSavedGuestToolsConfig(captureGuestRoot(a), s, port, vm.Name, vm.Directory, 0)
	vm.State = "running"
	a.populateGuestToolsDetail(captureGuestRoot(a), &vm, 0)
	if s.Port() != 0 || s.HasVM(vm.Name) {
		t.Fatal("fallback registered without lifecycle observation")
	}
}

func TestGuestToolsExitBeforeFirstRunningSample(t *testing.T) {
	root := t.TempDir()
	vm := folderTestVM(t, root)
	a := &App{cfg: &config.Config{DataRoot: root}, lifecycleSvc: &lifecycle.Service{}}
	s, _, err := a.ensureGuestToolsBridge()
	if err != nil {
		t.Fatal(err)
	}
	defer a.stopGuestTools()
	key := vmKey(vm.Name)
	state := guestState(a, vm.Name)
	a.vm.transitions = map[string]string{key: "starting"}
	state.inFlightStart = 1
	c := guesttools.VMConfig{VMName: vm.Name}
	c.SetIntegration(true)
	if _, err := publishGuest(a, s, vm.Directory, &c, c); err != nil {
		t.Fatal(err)
	}
	life, _ := s.Instance(key)
	a.mu.Lock()
	a.vm.lastVMsAt = time.Now()
	a.mu.Unlock()
	select {
	case <-life.Done():
		t.Fatal("stopped during Start")
	case <-time.After(350 * time.Millisecond):
	}
	a.mu.Lock()
	state.inFlightStart = 0
	oldScan := a.vm.scanner.Next()
	state.barrier = a.vm.scanner.Next()
	a.vm.observed.Order = oldScan
	a.vm.lastVMsAt = time.Now()
	a.mu.Unlock()
	select {
	case <-life.Done():
		t.Fatal("pre-start scan retired a new instance")
	case <-time.After(350 * time.Millisecond):
	}
	a.mu.Lock()
	a.vm.observed.Order = a.vm.scanner.Next()
	a.vm.lastVMsAt = time.Now()
	a.mu.Unlock()
	select {
	case <-life.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stuck starting transition prevented cleanup")
	}
	if s.Port() != 0 {
		t.Fatal("still listening")
	}
}

func TestGuestToolsDeleteDoesNotTransferOptIn(t *testing.T) {
	root := t.TempDir()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: &config.Config{DataRoot: root}, pluginGeneration: pluginGeneration{pluginMgr: mgr}}
	for _, k := range []string{"mac", vmKey("mac")} {
		if err := mgr.SetSettings(builtin.IDGuestTools, k, map[string]any{builtin.IntegrationSetting: "true"}); err != nil {
			t.Fatal(err)
		}
	}
	reg := mgr.Registry()
	const id = driver.BuiltinReimsMacOSDriverID
	drv := &appSecondDriver{id: id, vms: []driver.VMInfo{{Name: "mac", DriverID: id, Directory: t.TempDir(), State: "stopped"}}}
	if err := reg.Register(plugin.PluginDef{Manifest: plugin.Manifest{ID: "test.delete", Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true, Activate: func(_ context.Context, sc *plugin.Scope) error {
		reg.RegisterGuestDriver(sc, id, drv)
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	a.lifecycleSvc = lifecycle.New(reg, driver.NewRouter(reg, nil), nil)
	if err := a.DeleteVM(id, "mac", true); err != nil {
		t.Fatal(err)
	}
	if choice := guestChoice(a, "mac"); choice == nil || !*choice {
		t.Fatal("kept files lost preference")
	}
	if err := a.DeleteVM(id, "mac", false); err != nil {
		t.Fatal(err)
	}
	if drv.deletes != 2 {
		t.Fatal("driver did not delete both registrations")
	}
	mgr.Close()
	reloaded, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, HostVersion: "0.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	a.pluginMgr = reloaded
	for _, k := range []string{"mac", vmKey("mac")} {
		if reloaded.GetSettings(builtin.IDGuestTools, k, false)[builtin.IntegrationSetting] == "true" {
			t.Fatal("stale key", k)
		}
	}
	vm := folderTestVM(t, root)
	c, err := guestlink.Configure(nil, vm.Directory, "mac", false, guestChoice(a, "mac"))
	if err != nil || c.IntegrationAllowed() || c.Token != "" {
		t.Fatal("same-name replacement inherited opt-in", err)
	}
}
