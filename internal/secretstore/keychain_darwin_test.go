//go:build darwin && cgo

package secretstore

import (
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestKeychainIntegration(t *testing.T) {
	if os.Getenv("REIMS_TEST_KEYCHAIN") != "1" {
		t.Skip("opt in to isolated login Keychain integration with REIMS_TEST_KEYCHAIN=1")
	}
	account := keychainAccount("test-" + rand.Text())
	// Add first. Even a collision will not cause a read or deletion of an
	// existing entry. The cleanup command receives public identifiers only.
	key := make([]byte, 32)
	rand.Read(key)
	defer clear(key)
	if status := account.access(key, true); status != 0 {
		t.Fatal(keychainError(status))
	}
	t.Cleanup(func() {
		if err := exec.Command("/usr/bin/security", "delete-generic-password", "-s", "io.github.Nwflower.Reims-Go.plugin-secrets", "-a", string(account)).Run(); err != nil {
			t.Errorf("delete isolated Keychain item %s: %v", account, err)
		}
	})
	scope := Scope{"fixture", "test-vm", "password"}
	store := NewVault(account.load)
	text := rand.Text()
	value, err := store.Protect(scope, text)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewVault(account.load).Open(scope, value)
	if err != nil || got != text {
		t.Fatalf("Keychain round-trip failed: %v", err)
	}
}

func TestKeychainStatus(t *testing.T) {
	for _, tc := range []struct{ got, want error }{{keychainError(-128), ErrDenied}, {keychainError(-25293), ErrDenied}, {keychainError(-25300), ErrUnavailable}, {keychainError(-25308), ErrUnavailable}, {keychainError(-26275), ErrCorrupt}} {
		if !errors.Is(tc.got, tc.want) {
			t.Errorf("unexpected category %v, expected %v", tc.got, tc.want)
		}
	}
}
