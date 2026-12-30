package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/privsock"
)

func TestGuestToolsRepairsMovedSharedDir(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		detail     bool
		changePort bool
		emptyPath  bool
	}{
		{name: "saved_config_same_port"},
		{name: "saved_config_changed_port", changePort: true},
		{name: "saved_config_empty_path", emptyPath: true},
		{name: "detail", detail: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root := t.TempDir()
			vm := folderTestVM(t, folderTestDir(t, root, "current"))
			srv := guesttools.NewTransportServer(nil)
			port, err := srv.Start(-1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = srv.Close(context.Background()) })
			a := &App{cfg: &config.Config{DataRoot: filepath.Dir(vm.Directory)}, guestTools: srv}
			wantDir := a.vmSharedDir(vm.Name)
			folderTestDir(t, wantDir)
			if err := os.WriteFile(filepath.Join(wantDir, "current.txt"), []byte("current"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := guesttools.VMConfig{VMName: vm.Name, Token: strings.Repeat("a", 64), Port: port}
			if !scenario.emptyPath {
				cfg.SharedDir = folderTestDir(t, root, "previous", "shared", vm.Name)
				if err := os.WriteFile(filepath.Join(cfg.SharedDir, "previous.txt"), []byte("previous"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario.changePort {
				cfg.Port++
			}
			if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
				t.Fatal(err)
			}

			epoch := a.vmDeleteEpoch(vm.Name)
			if scenario.detail {
				vm.State = "running"
				a.populateGuestToolsDetail(captureGuestRoot(a), &vm, epoch)
				if !vm.GuestToolsConfigured || vm.SharedDir != wantDir {
					t.Fatalf("configured = %v, detail SharedDir = %q, want %q", vm.GuestToolsConfigured, vm.SharedDir, wantDir)
				}
			} else {
				a.registerSavedGuestToolsConfig(captureGuestRoot(a), srv, port, vm.Name, vm.Directory, epoch)
			}
			saved, ok, err := guesttools.ReadVMConfigStrict(vm.Directory)
			if scenario.changePort {
				if err != nil || !ok || !saved.NeedsReinstall || saved.Token != "" || srv.HasVM(vm.Name) {
					t.Fatal("stale endpoint was reused")
				}
				return
			}
			if err != nil || !ok || saved.SharedDir != wantDir || saved.Port != port || saved.Token != cfg.Token {
				t.Fatalf("saved config present = %v, SharedDir = %q, port = %d, token preserved = %v, err = %v",
					ok, saved.SharedDir, saved.Port, saved.Token == cfg.Token, err)
			}
			req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/v1/files?sync=1", port), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || !strings.HasSuffix(string(body), "\tcurrent.txt\n") ||
				strings.Contains(string(body), "previous.txt") {
				t.Fatalf("registered share listing: %s %q (%v)", resp.Status, body, err)
			}
		})
	}
}

func TestRootSwitchRetiresFallbackGuestTools(t *testing.T) {
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(t.TempDir(), "location.json"))
	a := &App{cfg: config.Default(), ctx: t.Context()}
	a.cfg.DataRoot = t.TempDir()
	old, _, err := a.ensureGuestToolsBridge()
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close(context.Background())
	if _, err := old.ActivateVM(guesttools.VMConfig{VMName: "only-in-a", Token: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if !old.HasVM("only-in-a") || a.pluginMgr != nil {
		t.Fatal("expected fallback registration in A")
	}
	next := config.Default()
	next.DataRoot = t.TempDir()
	if err := next.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := a.publishDataRoot(next, dataroot.Status{Dir: next.DataRoot}, nil); err != nil {
		t.Fatal(err)
	}
	if old.Port() != 0 || a.guestTools != nil {
		t.Fatal("fallback bridge still active after publishing B")
	}
	a.reloadPlugins()
	defer a.shutdownPlugins()
	if a.currentPlugins().pluginMgr == nil {
		t.Fatal("B did not initialize its plugin manager")
	}
	current, _, err := a.ensureGuestToolsBridge()
	if err != nil {
		t.Fatal(err)
	}
	if current == old || current.HasVM("only-in-a") {
		t.Fatal("B inherited A's fallback registry")
	}
}

func TestFrozenGuestToolsQueriesDoNotRewriteConfig(t *testing.T) {
	t.Run("repair", func(t *testing.T) { testFrozenGuestToolsQuery(t, true) })
	t.Run("already-current", func(t *testing.T) { testFrozenGuestToolsQuery(t, false) })
}

func testFrozenGuestToolsQuery(t *testing.T, repair bool) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(root, "location.json"))
	vm := folderTestVM(t, folderTestDir(t, root, "current"))
	srv := guesttools.NewTransportServer(nil)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())
	a := &App{cfg: &config.Config{DataRoot: filepath.Dir(vm.Directory)}, guestTools: srv}
	a.shell.core.AcquireVMMutation = config.AcquireVMMutation
	cfg := guesttools.VMConfig{VMName: vm.Name, Token: strings.Repeat("d", 64), Port: port, SharedDir: a.vmSharedDir(vm.Name)}
	if repair {
		cfg.Port++
		cfg.SharedDir = folderTestDir(t, root, "previous")
	}
	if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
		t.Fatal(err)
	}
	thaw, err := config.FreezeVMAdmission(t.Context(), a.cfg.DataRoot, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer thaw()
	epoch := a.vmDeleteEpoch(vm.Name)
	a.populateGuestToolsDetail(captureGuestRoot(a), &vm, epoch)
	a.registerSavedGuestToolsConfig(captureGuestRoot(a), srv, port, vm.Name, vm.Directory, epoch)
	saved, ok, err := guesttools.ReadVMConfigStrict(vm.Directory)
	if !vm.GuestToolsConfigured || err != nil || !ok || saved.SharedDir != cfg.SharedDir || saved.Port != cfg.Port {
		t.Fatalf("frozen read changed config: %v", err)
	}
	if _, err := os.Stat(a.vmSharedDir(vm.Name)); !os.IsNotExist(err) || srv.HasVM(vm.Name) {
		t.Fatalf("frozen query registered VM or created shared directory: %v", err)
	}
}

func TestDelayedGuestToolsWritesRejectedAfterRootSwitch(t *testing.T) {
	base := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", filepath.Join(base, "location.json"))
	vm := folderTestVM(t, folderTestDir(t, base, "current"))
	srv := guesttools.NewTransportServer(nil)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())
	a := &App{cfg: &config.Config{DataRoot: filepath.Dir(vm.Directory)}, guestTools: srv}
	a.shell.core.AcquireVMMutation = config.AcquireVMMutation
	cfg := guesttools.VMConfig{VMName: vm.Name, Token: strings.Repeat("d", 64), Port: port + 1, SharedDir: folderTestDir(t, base, "previous")}
	if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
		t.Fatal(err)
	}
	root := captureGuestRoot(a)
	epoch := a.vmDeleteEpoch(vm.Name)
	for _, dir := range []string{t.TempDir(), root.path} {
		a.mu.Lock()
		a.shell.dataRootGen++
		a.cfg = &config.Config{DataRoot: dir}
		a.mu.Unlock()
		a.populateGuestToolsDetail(root, &vm, epoch)
		a.registerSavedGuestToolsConfig(root, srv, port, vm.Name, vm.Directory, epoch)
		saved, ok, err := guesttools.ReadVMConfigStrict(vm.Directory)
		if err != nil || !ok || saved.SharedDir != cfg.SharedDir || saved.Port != cfg.Port || a.vm.mutations != 0 {
			t.Fatalf("stale write after switching to %q: %v", dir, err)
		}
	}
}

func TestGuestRegistrationDiscardedDuringRootSwitch(t *testing.T) {
	for _, path := range []string{"detail", "saved", "bridge"} {
		t.Run(path, func(t *testing.T) {
			dirA, dirB := t.TempDir(), t.TempDir()
			vm := folderTestVM(t, dirA)
			old, next := guesttools.NewTransportServer(nil), guesttools.NewTransportServer(nil)
			defer old.Close(context.Background())
			defer next.Close(context.Background())
			port, err := old.Start(-1)
			if err != nil {
				t.Fatal(err)
			}
			a := &App{cfg: &config.Config{DataRoot: dirA}, guestTools: old}
			cfg := guesttools.VMConfig{
				VMName: vm.Name, Token: strings.Repeat("a", 64), Port: port, SharedDir: a.vmSharedDir(vm.Name),
				SharedFolders: []guesttools.SharedFolderConfig{{
					ID: "work", Name: "Work", HostPath: t.TempDir(), VolumeGUID: "vol", Enabled: true,
				}},
			}
			if path == "bridge" {
				installDummyRuntime(t, dirA)
				a.cfg.ActiveRuntime = "test-rt"
				cfg.ManagementOutSock = privsock.VMSocketPath(vm.Directory, a.tempDir(), vm.Name, "gt-out.sock")
				cfg.ManagementInSock = privsock.VMSocketPath(vm.Directory, a.tempDir(), vm.Name, "gt-in.sock")
			}
			if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
				t.Fatal(err)
			}
			next.RegisterVM(guesttools.VMConfig{
				VMName: vm.Name, Token: strings.Repeat("b", 64), SharedDir: filepath.Join(dirB, "shared", vm.Name),
			})
			before := next.RegistrationGen(vm.Name)
			if before == 0 {
				t.Fatal("missing B registration")
			}

			// Volume resolution runs after the snapshot and before registry publication.
			resolving, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			a.net.resolveFolderVolume = func(path string) (host.DirectoryVolume, error) {
				close(resolving)
				<-resume
				return host.DirectoryVolume{CanonicalPath: path, VolumeGUID: "vol", FixedInternal: true}, nil
			}
			root := captureGuestRoot(a)
			go func() {
				defer close(done)
				if path == "detail" {
					vm.State = "running"
					a.populateGuestToolsDetail(root, &vm, 0)
				} else if path == "bridge" {
					a.registerSavedGuestToolsConfig(root, old, port, vm.Name, vm.Directory, 0, "bridge")
				} else {
					a.registerSavedGuestToolsConfig(root, old, port, vm.Name, vm.Directory, 0)
				}
			}()
			select {
			case <-resolving:
			case <-done:
				t.Fatal("registration skipped before barrier")
			case <-time.After(5 * time.Second):
				close(resume)
				t.Fatal("registration did not reach barrier")
			}
			checkListeners := func(want bool) {
				if path != "bridge" {
					return
				}
				for _, sock := range []string{cfg.ManagementOutSock, cfg.ManagementInSock} {
					c, err := net.DialTimeout("unix", sock, time.Second)
					if err == nil {
						c.Close()
					}
					if (err == nil) != want {
						t.Errorf("management listener %q: want reachable=%t, err=%v", sock, want, err)
					}
				}
			}
			checkListeners(true)
			a.mu.Lock()
			a.shell.dataRootGen++
			a.cfg, a.guestTools = &config.Config{DataRoot: dirB}, next
			a.mu.Unlock()
			close(resume)
			<-done
			checkListeners(false)
			if old.HasVM(vm.Name) || next.RegistrationGen(vm.Name) != before {
				t.Fatal("stale configuration published after root switch")
			}
			if path == "detail" && (!vm.GuestToolsConfigured || vm.SharedDir != cfg.SharedDir) {
				t.Fatal("detail lost the original library snapshot")
			}
		})
	}
}

func TestPopulateGuestToolsDetailSkipsDeletedVM(t *testing.T) {
	root := t.TempDir()
	vm := folderTestVM(t, folderTestDir(t, root, "current"))
	a := &App{cfg: &config.Config{DataRoot: filepath.Dir(vm.Directory)}}
	oldDir := folderTestDir(t, root, "previous", "shared", vm.Name)
	cfg := guesttools.VMConfig{VMName: vm.Name, Token: strings.Repeat("b", 64), Port: 19847, SharedDir: oldDir}
	if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(vm.Directory, "vm.toml")); err != nil {
		t.Fatal(err)
	}

	a.populateGuestToolsDetail(captureGuestRoot(a), &vm, a.vmDeleteEpoch(vm.Name))
	if vm.GuestToolsConfigured {
		t.Fatal("deleted VM should not be marked configured")
	}
	saved, ok, err := guesttools.ReadVMConfigStrict(vm.Directory)
	if err != nil || !ok || saved.SharedDir != oldDir {
		t.Fatalf("deleted VM config was modified: ok=%v sharedDir=%q want=%q err=%v", ok, saved.SharedDir, oldDir, err)
	}
}

func TestSharedFolderFlowAlignsMovedSharedDirAndNilCfg(t *testing.T) {
	t.Setenv("LOCALAPPDATA", "")
	root := t.TempDir()
	preserved := folderTestDir(t, root, "custom-shared")
	nilCfgApp := &App{}
	validated, _ := nilCfgApp.validatedShareConfig(guesttools.VMConfig{
		VMName:    "mac",
		Token:     strings.Repeat("c", 64),
		SharedDir: preserved,
	})
	if validated.SharedDir != preserved {
		t.Fatalf("nil cfg should preserve SharedDir: got %q want %q", validated.SharedDir, preserved)
	}

	vm := folderTestVM(t, folderTestDir(t, root, "current"))
	srv := guesttools.NewTransportServer(nil)
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	a := &App{cfg: &config.Config{DataRoot: filepath.Dir(vm.Directory)}, guestTools: srv}
	a.net.resolveFolderVolume = func(path string) (host.DirectoryVolume, error) {
		return host.DirectoryVolume{CanonicalPath: path, VolumeGUID: "vol-1", FixedInternal: true}, nil
	}
	wantDir := a.vmSharedDir(vm.Name)
	folderTestDir(t, wantDir)
	oldDir := folderTestDir(t, root, "previous", "shared", vm.Name)
	cfg := guesttools.VMConfig{
		VMName:    vm.Name,
		Token:     strings.Repeat("d", 64),
		Port:      19847,
		SharedDir: oldDir,
		SharedFolders: []guesttools.SharedFolderConfig{
			{ID: "current", Name: "Current", HostPath: wantDir, VolumeGUID: "vol-1", Enabled: true},
		},
	}
	if err := guesttools.SaveVMConfig(vm.Directory, cfg); err != nil {
		t.Fatal(err)
	}
	// validatedShareConfig aligns SharedDir to wantDir, so an entry pointing at wantDir cannot resolve.
	aligned, settings := a.validatedShareConfig(cfg)
	if aligned.SharedDir != wantDir || len(aligned.ResolvedFolders) != 0 || settings.Folders[0].Available {
		t.Fatalf("validatedShareConfig did not align SharedDir: got=%q resolved=%d folder=%+v",
			aligned.SharedDir, len(aligned.ResolvedFolders), settings.Folders[0])
	}
	// Adding the old moved SharedDir succeeds because changeVMSharedFolder aligns SharedDir to wantDir.
	if _, err := a.changeVMSharedFolder(vm.Name, vm.Directory, "", "add", oldDir, a.vmDeleteEpoch(vm.Name)); err != nil {
		t.Fatalf("add previous shared dir after move: %v", err)
	}
	saved, ok, err := guesttools.ReadVMConfigStrict(vm.Directory)
	if err != nil || !ok || saved.SharedDir != wantDir {
		t.Fatalf("changeVMSharedFolder did not align SharedDir: ok=%v got=%q want=%q err=%v", ok, saved.SharedDir, wantDir, err)
	}
}
