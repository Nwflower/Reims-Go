package app

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestListAutoInstallersZeroResidueWhenDisabled(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    a.cfg.DataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	a.pluginMgr = mgr

	// Register a mock auto-installer plugin.
	if err := mgr.Registry().Register(plugin.PluginDef{
		Manifest: plugin.Manifest{
			Schema:  1,
			ID:      "test.autoinstall",
			Version: "1.0.0",
			Name:    plugin.LocalizedText{EnUS: "Test AutoInstall"},
			Entry:   plugin.Entry{Sidecar: "bin/auto.exe"},
			Contributes: plugin.Contributes{
				AutoInstallers: []plugin.AutoInstallerContribution{{
					ID:                       "macos-local",
					Title:                    plugin.LocalizedText{EnUS: "macOS Auto-Install"},
					GuestFamilies:            []string{"macos"},
					RequiresOfflineInstaller: true,
				}},
			},
		},
		Source:  plugin.SourceDevLink,
		Trust:   plugin.TrustDev,
		Desired: true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())

	got := a.ListAutoInstallers("macos")
	if len(got) != 1 || got[0].PluginID != "test.autoinstall" || got[0].SecretSetting != "account_password" {
		t.Fatalf("expected 1 enabled macOS auto-installer, got %+v", got)
	}
	if len(a.ListAutoInstallers("linux")) != 0 {
		t.Fatal("macOS-only auto-installer must not match linux family")
	}

	// Disabling the plugin removes the contribution with zero residue.
	if err := mgr.Registry().SetDesired(t.Context(), "test.autoinstall", false); err != nil {
		t.Fatal(err)
	}
	mgr.Registry().Reconcile(t.Context())
	if len(a.ListAutoInstallers("macos")) != 0 {
		t.Fatal("disabled auto-installer must leave zero providers")
	}
}
