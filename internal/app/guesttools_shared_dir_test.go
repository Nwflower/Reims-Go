package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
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
				a.populateGuestToolsDetail(&vm, epoch)
				if !vm.GuestToolsConfigured || vm.SharedDir != wantDir {
					t.Fatalf("configured = %v, detail SharedDir = %q, want %q", vm.GuestToolsConfigured, vm.SharedDir, wantDir)
				}
			} else {
				a.registerSavedGuestToolsConfig(srv, port, vm.Name, vm.Directory, epoch)
			}
			saved, ok, err := guesttools.ReadVMConfigStrict(vm.Directory)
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

	a.populateGuestToolsDetail(&vm, a.vmDeleteEpoch(vm.Name))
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
