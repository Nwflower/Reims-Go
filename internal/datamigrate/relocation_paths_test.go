package datamigrate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestPrepareRelocationRewritesOnlyCopiedSettings(t *testing.T) {
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	base := t.TempDir()
	source, target := filepath.Join(base, "old folder"), filepath.Join(base, "new folder")
	oldVM := filepath.Join(VMRoot(source), "mac")
	newVM := filepath.Join(VMRoot(target), "mac")
	oldSocket := filepath.Join(oldVM, "mgmt.sock")
	outside := filepath.Join(base, "outside.sock")
	gpu := filepath.Join(oldVM, "gpu.json")
	cfg := &config.Config{DataRoot: target, DefaultGPU: gpu}
	configJSON := fmt.Sprintf(`{"management_out_sock":%q,"management_in_sock":%q,"future":9223372036854775807}`, oldSocket, outside)
	token := "file=" + filepath.ToSlash(gpu)
	ledger := fmt.Sprintf(`{"version":1,"owners":{"host":[{"key":"disk","tokens":["-drive",%q]}]}}`, token)
	previousExtra := `-name 'My guest' -drive file="` + filepath.ToSlash(gpu) + `",format=raw -append boot\ flag`
	network := fmt.Sprintf(`{"version":1,"previous_extra":%q}`, previousExtra)
	for _, root := range []string{source, target} {
		mkVM(t, root, "mac", map[string]string{"vm.toml": "name='mac'\ndisk='disk.qcow2'", "gpu.json": "{}", guesttools.ConfigFileName: configJSON, plugin.ArgLedgerFileName: ledger, reims.NetworkRecordFile: network})
		registry := filepath.Join((&config.Config{DataRoot: root}).XDGConfigDir(), "reims-ctl")
		if err := os.MkdirAll(registry, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(registry, "vms.toml"), []byte(fmt.Sprintf("[[vm]]\nname='mac'\ndir=%q\n", oldVM)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := PrepareRelocation(t.Context(), source, cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultGPU != filepath.Join(newVM, "gpu.json") {
		t.Fatalf("default GPU = %q", cfg.DefaultGPU)
	}
	record, err := reims.ReadNetworkRecord(newVM)
	if err != nil {
		t.Fatal(err)
	}
	args, err := reims.ShellArgs(record.PreviousExtra)
	want := []string{"-name", "My guest", "-drive", "file=" + filepath.ToSlash(cfg.DefaultGPU) + ",format=raw", "-append", "boot flag"}
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("network recovery args = %q, err = %v", args, err)
	}
	raw, err := os.ReadFile(filepath.Join(newVM, guesttools.ConfigFileName))
	var guest struct {
		Out    string `json:"management_out_sock"`
		In     string `json:"management_in_sock"`
		Future int64
	}
	if err != nil || json.Unmarshal(raw, &guest) != nil || guest.Out != filepath.Join(newVM, "mgmt.sock") || guest.In != outside || guest.Future != 9223372036854775807 {
		t.Fatalf("target config = %s (%v)", raw, err)
	}
	result, err := plugin.LoadArgLedger(newVM)
	if err != nil || len(result.Owners["host"]) != 1 || len(result.Owners["host"][0].Tokens) != 2 ||
		result.Owners["host"][0].Tokens[1] != `"file=`+filepath.ToSlash(cfg.DefaultGPU)+`"` {
		t.Fatalf("target ledger = %+v (%v)", result, err)
	}
	raw, err = os.ReadFile(filepath.Join(oldVM, guesttools.ConfigFileName))
	if err != nil || !bytes.Equal(raw, []byte(configJSON)) {
		t.Fatalf("source config changed: %v", err)
	}

	invalid := []byte(fmt.Sprintf(`{"socket_path":%q,"previous_extra":"-name 'unfinished"}`, oldSocket))
	networkPath := filepath.Join(newVM, reims.NetworkRecordFile)
	if err := os.WriteFile(networkPath, invalid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareRelocation(t.Context(), source, cfg); err == nil {
		t.Fatal("migration accepted invalid network recovery arguments")
	}
	if raw, err := os.ReadFile(networkPath); err != nil || !bytes.Equal(raw, invalid) {
		t.Fatalf("partially rewrote the invalid recovery record: %s, err = %v", raw, err)
	}
}

func TestRelocateMetadataRefusesExternalDependencies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	original := []byte(`{"plugins":{"example":{"dev_path":"old","app_settings":{"dev_path":"untouched"}}}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	fields := metadataFields{"plugins/*/dev_path": func(string) (string, error) { return "copy", nil }}
	if err := relocateMetadata(path, false, fields); err == nil {
		t.Fatal("external metadata may depend on the old folder")
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, original) {
		t.Fatalf("external settings changed: %v", err)
	}
	if err := relocateMetadata(path, true, fields); err != nil {
		t.Fatal(err)
	}
	var pluginState plugin.StateFile
	raw, err = os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &pluginState) != nil || pluginState.Plugins["example"].DevPath != "copy" ||
		pluginState.Plugins["example"].AppSettings["dev_path"] != "untouched" {
		t.Fatalf("rewrote an unrelated plugin setting: %s, %v", raw, err)
	}
}
