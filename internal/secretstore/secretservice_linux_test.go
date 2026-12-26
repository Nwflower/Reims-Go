//go:build linux

package secretstore

import (
	"bytes"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
)

func isolateSecretConfig(t *testing.T) string {
	t.Helper()
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("HOME", cfgHome)
	return cfgHome
}

func TestSecretServiceFallbackRoundTrip(t *testing.T) {
	isolateSecretConfig(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing-bus"))

	if _, err := Native().Protect(Scope{"plugin", "vm", "token"}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	path, err := fallbackKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("fallback key perm = %o, want 0600", info.Mode().Perm())
	}

	scope := Scope{"plugin", "vm", "token"}
	text := rand.Text()
	value, err := Native().Protect(scope, text)
	if err != nil {
		t.Fatal(err)
	}
	envelope, ok := value.(map[string]any)
	if !ok {
		t.Fatal("linux credentials must use a non-string envelope")
	}
	encoded, _ := envelope[marker].(string)
	if len(encoded) < len(secretServicePrefix) || encoded[:len(secretServicePrefix)] != secretServicePrefix {
		t.Fatalf("envelope = %q", encoded)
	}
	got, err := Native().Open(scope, value)
	if err != nil || got != text {
		t.Fatalf("round trip: %v", err)
	}

	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Native().Open(scope, map[string]any{marker: secretServicePrefix + "!!!!"}); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("corrupt envelope: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(saved, after) {
		t.Fatal("failed decrypt replaced the fallback master key")
	}
}

func TestSecretServiceMarkerBlocksFallbackKeyCreate(t *testing.T) {
	isolateSecretConfig(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing-bus"))
	originPath, err := keyOriginPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeKeyOrigin(originPath, secretServiceOrigin); err != nil {
		t.Fatal(err)
	}
	if _, err := loadMasterKey(true); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("headless write returned %v, want ErrUnavailable", err)
	}
	path, err := fallbackKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("Secret Service origin marker allowed a fallback master key")
	}
}

func TestSecretServiceReadDoesNotCreateFallbackKey(t *testing.T) {
	isolateSecretConfig(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "missing-bus"))
	if _, err := loadMasterKey(false); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("read created a key or returned %v", err)
	}
	path, err := fallbackKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("read wrote a fallback master key")
	}
}

func TestSecretServiceRejectsForeignEnvelopes(t *testing.T) {
	store := newVault(secretServicePrefix, func(create bool) ([]byte, error) {
		if create {
			t.Fatal("read tried to generate a new key")
		}
		return nil, ErrDenied
	})
	if _, err := store.Open(Scope{}, map[string]any{marker: "keychain:v1:AAAA"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("foreign envelope: %v", err)
	}
}

func TestSecretServiceLiveRoundTrip(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("live Secret Service needs a session bus")
	}
	account := "test-" + rand.Text()
	raw, err := secretServiceMasterKey(account, true)
	if secretServiceUnavailable(err) {
		t.Skip("live Secret Service is unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := deleteSecretItem(account); err != nil {
			t.Errorf("delete isolated Secret Service item: %v", err)
		}
	})
	store := newVault(secretServicePrefix, func(create bool) ([]byte, error) {
		return secretServiceMasterKey(account, create)
	})
	scope := Scope{"fixture", "test-vm", "password"}
	text := rand.Text()
	value, err := store.Protect(scope, text)
	if err != nil {
		t.Fatal(err)
	}
	got, err := newVault(secretServicePrefix, func(create bool) ([]byte, error) {
		return secretServiceMasterKey(account, create)
	}).Open(scope, value)
	if err != nil || got != text {
		t.Fatalf("Secret Service round-trip failed: %v", err)
	}
	again, err := secretServiceMasterKey(account, false)
	if err != nil || !bytes.Equal(again, raw) {
		t.Fatal("Secret Service replaced an existing master key")
	}
}

func TestProviderName(t *testing.T) {
	if Provider != "secret_service" {
		t.Fatalf("Provider = %q", Provider)
	}
}

func deleteSecretItem(account string) error {
	conn, err := connectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	item, err := findSecretItem(conn, account)
	if err != nil || item == "" {
		return err
	}
	var prompt dbus.ObjectPath
	if err := conn.Object(secretsBusName, item).Call(secretsItem+".Delete", 0).Store(&prompt); err != nil {
		return err
	}
	if prompt != "" && prompt != "/" {
		return ErrDenied
	}
	return nil
}
