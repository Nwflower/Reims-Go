package plugin

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/secretstore"
)

const secretPlugin = "test.vault"

func newSecretManager(t *testing.T, root string, store secretstore.Store) *Manager {
	t.Helper()
	mgr, err := NewManager(ManagerOptions{DataRoot: root, Secrets: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	def := PluginDef{
		Manifest: Manifest{
			ID: secretPlugin, Version: "1.0.0",
			Settings: &SettingsSchema{
				Scope:      "both",
				Properties: map[string]SettingProperty{"token": {Type: "string", Secret: true}, "device": {Type: "string"}},
			},
		},
		Source: SourceBuiltin, Desired: true,
	}
	if err := mgr.Registry().Register(def); err != nil {
		t.Fatal(err)
	}
	return mgr
}

func fixtureVault() secretstore.Store {
	key := make([]byte, 32)
	rand.Read(key)
	return secretstore.NewVault(func(bool) ([]byte, error) { return bytes.Clone(key), nil })
}

func TestSecretMigrationAndReload(t *testing.T) {
	root, store := t.TempDir(), fixtureVault()
	mgr := newSecretManager(t, root, store)
	if _, err := mgr.SecretSetting(secretPlugin, "", "token"); !errors.Is(err, ErrSecretEmpty) {
		t.Fatal("missing secret misclassified")
	}
	text := rand.Text()
	mgr.state.Plugins[secretPlugin] = &PluginRecord{ID: secretPlugin, AppSettings: map[string]any{"token": text, "enabled": false}}
	if err := mgr.store.Save(mgr.state); err != nil {
		t.Fatal(err)
	}
	if got, err := mgr.DownloaderSettings(secretPlugin); err != nil || got["token"] != text || len(got) != 1 {
		t.Fatalf("legacy downloader migration failed: %v", err)
	}
	if got := mgr.GetSettings(secretPlugin, "vm", true); got["token"] != "••••••••" {
		t.Fatal("inherited secret not masked")
	}
	if _, err := mgr.SecretSetting(secretPlugin, "vm", "token"); !errors.Is(err, ErrSecretEmpty) {
		t.Fatal("VM-specific access inherited an app secret")
	}
	for _, suffix := range []string{"", ".bak"} {
		data, err := os.ReadFile(mgr.store.Path() + suffix)
		if err != nil || bytes.Contains(data, []byte(text)) {
			t.Fatal("legacy secret not protected on disk")
		}
		var state StateFile
		if err := json.Unmarshal(data, &state); err != nil {
			t.Fatal(err)
		}
		v := state.Plugins[secretPlugin].AppSettings["token"]
		if got, err := store.Open(secretstore.Scope{Plugin: secretPlugin, Setting: "token"}, v); err != nil || got != text {
			t.Fatalf("protected state failed to round-trip: %v", err)
		}
	}
	mgr.Close()
	mgr = newSecretManager(t, root, store)
	if err := mgr.SetSettings(secretPlugin, "", map[string]any{"token": "••••••••"}); err != nil {
		t.Fatal(err)
	}
	if got, err := mgr.SecretSetting(secretPlugin, "", "token"); err != nil || got != text {
		t.Fatalf("reload failed: %v", err)
	}
	if mgr.GetSettings(secretPlugin, "", false)["enabled"] != false {
		t.Fatal("unrelated setting changed")
	}
}

func TestSecretSchemaRemovedDuringAuthorization(t *testing.T) {
	var mgr *Manager
	store := secretstore.NewVault(func(bool) ([]byte, error) {
		if err := mgr.Registry().Unregister(t.Context(), secretPlugin); err != nil {
			return nil, err
		}
		key := make([]byte, 32)
		rand.Read(key)
		return key, nil
	})
	mgr = newSecretManager(t, t.TempDir(), store)
	value := map[string]any{"token": rand.Text()}
	if err := mgr.SetDeclaredSettings(secretPlugin, "", value); !errors.Is(err, errSettingsChanged) {
		t.Fatalf("stale schema accepted: %v", err)
	}
	if err := mgr.SetDeclaredSettings(secretPlugin, "", value); err == nil {
		t.Fatal("accepted missing plugin schema")
	}
	if mgr.SettingConfigured(secretPlugin, "", "token") {
		t.Fatal("revived settings after removal")
	}
	mgr.state.Plugins[secretPlugin] = &PluginRecord{ID: secretPlugin, AppSettings: value}
	if len(mgr.GetSettings(secretPlugin, "", true)) != 0 {
		t.Fatal("exposed legacy secret without a schema")
	}
}

func TestSecretDeniedPreventsCleanupAndLogsNoValues(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	store := secretstore.NewVault(func(create bool) ([]byte, error) {
		if !create {
			return nil, secretstore.ErrDenied
		}
		return bytes.Clone(key), nil
	})
	mgr := newSecretManager(t, t.TempDir(), store)
	text := rand.Text()
	var log bytes.Buffer
	mgr.opts.Logger = func(source, line string) { log.WriteString(source + line) }
	if err := mgr.SetSettings(secretPlugin, "vm", map[string]any{"token": text}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetSecretSetting(secretPlugin, "vm", "token", ""); !errors.Is(err, secretstore.ErrDenied) {
		t.Fatalf("denial lost: %v", err)
	}
	if mgr.GetSettings(secretPlugin, "vm", true)["token"] != "••••••••" {
		t.Fatal("inaccessible credential lost")
	}
	if log.Len() == 0 || bytes.Contains(log.Bytes(), []byte(text)) {
		t.Fatal("missing or unsafe cleanup diagnostic")
	}
}

func TestVersionedDeviceIdentifierIsNotSecret(t *testing.T) {
	mgr := newSecretManager(t, t.TempDir(), fixtureVault())
	for _, id := range []string{"qxl:v1:display", "qxl:v2:display"} {
		if err := mgr.SetSettings(secretPlugin, "", map[string]any{"device": id}); err != nil {
			t.Fatal(err)
		}
		if mgr.GetSettings(secretPlugin, "", true)["device"] != id {
			t.Fatal("ordinary identifier was masked")
		}
	}
}

func TestSecretRefusesUnreadableOverwrite(t *testing.T) {
	mgr := newSecretManager(t, t.TempDir(), fixtureVault())
	for _, value := range []any{"dpapi:v1:AAAA", "future:v2:AAAA", map[string]any{"$secret": "keychain:v1:AAAA"}, false, nil} {
		mgr.state.Plugins[secretPlugin] = &PluginRecord{ID: secretPlugin, AppSettings: map[string]any{"token": value}}
		if _, err := mgr.DownloaderSettings(secretPlugin); err == nil || errors.Is(err, ErrSecretEmpty) {
			t.Fatal("unreadable value returned or treated as empty")
		}
		for _, replacement := range []string{"", rand.Text()} {
			if err := mgr.SetSettings(secretPlugin, "", map[string]any{"token": replacement}); err == nil {
				t.Fatal("overwrote unreadable credential")
			}
			if !reflect.DeepEqual(mgr.state.Plugins[secretPlugin].AppSettings["token"], value) {
				t.Fatal("unreadable value changed")
			}
		}
	}
}

func TestSecretWriteFailureRestoresState(t *testing.T) {
	mgr := newSecretManager(t, t.TempDir(), fixtureVault())
	text := rand.Text()
	if err := mgr.SetSettings(secretPlugin, "vm", map[string]any{"token": text}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mgr.store.Path()+".bak", 0700); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetSettings(secretPlugin, "vm", map[string]any{"token": rand.Text(), "other": true}); err == nil {
		t.Fatal("expected backup failure")
	}
	if mgr.SettingConfigured(secretPlugin, "vm", "other") {
		t.Fatal("partial update survived")
	}
	if got, err := mgr.SecretSetting(secretPlugin, "vm", "token"); err != nil || got != text {
		t.Fatalf("prior credential lost: %v", err)
	}
}

func TestSecretAuthorizationConcurrentChange(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	entered, release := make(chan struct{}), make(chan struct{})
	store := secretstore.NewVault(func(create bool) ([]byte, error) {
		if create {
			select {
			case <-entered:
			default:
				close(entered)
				<-release
			}
		}
		return bytes.Clone(key), nil
	})
	mgr := newSecretManager(t, t.TempDir(), store)
	result := make(chan error, 1)
	go func() { result <- mgr.SetSettings(secretPlugin, "", map[string]any{"token": rand.Text()}) }()
	<-entered
	winner := rand.Text()
	write := make(chan error, 1)
	go func() { write <- mgr.SetSettings(secretPlugin, "", map[string]any{"token": winner}) }()
	select {
	case err := <-write:
		close(release)
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("credential provider blocked the manager lock")
	}
	if err := <-result; !errors.Is(err, errSettingsChanged) {
		t.Fatalf("stale write: %v", err)
	}
	if got, err := mgr.SecretSetting(secretPlugin, "", "token"); err != nil || got != winner {
		t.Fatalf("concurrent update lost: %v", err)
	}
}
