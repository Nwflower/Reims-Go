package secretstore

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
)

func TestVaultScopeAndFormat(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	vault := NewVault(func(bool) ([]byte, error) { return bytes.Clone(key), nil })
	scope := Scope{"plugin", "driver:虚拟机 1", "login"}
	text := rand.Text()
	first, err := vault.Protect(scope, text)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := first.(string); ok {
		t.Fatal("old clients would read the envelope as a password")
	}
	data, err := json.Marshal(first)
	if err != nil || bytes.Contains(data, []byte(text)) {
		t.Fatal("unsafe serialized credential")
	}
	var saved any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if got, err := vault.Open(scope, saved); got != text || err != nil {
		t.Fatalf("round trip failed: %v", err)
	}
	second, err := vault.Protect(scope, text)
	if err != nil || first.(map[string]any)[marker] == second.(map[string]any)[marker] {
		t.Fatal("nonce reused")
	}
	for _, moved := range []Scope{{"other", scope.VM, scope.Setting}, {scope.Plugin, "", scope.Setting}, {scope.Plugin, "different:虚拟机 1", scope.Setting}, {scope.Plugin, scope.VM, "different"}} {
		if _, err := vault.Open(moved, saved); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("moved secret: %v", err)
		}
	}
	key[0] ^= 1
	if _, err := vault.Open(scope, saved); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("changed key: %v", err)
	}
}

func TestVaultRejectsUnknownAndCorruptValues(t *testing.T) {
	store := NewVault(func(create bool) ([]byte, error) {
		if create {
			t.Fatal("read tried to generate a new key")
		}
		return nil, ErrDenied
	})
	for _, tc := range []struct {
		value any
		want  error
	}{
		{"dpapi:v1:AAAA", ErrUnsupported}, {"dpapi:v2:", ErrUnsupported}, {"future:v3:data", ErrUnsupported},
		{map[string]any{marker: "keychain:v2:data"}, ErrUnsupported}, {map[string]any{marker: "keychain:v1:!!!!"}, ErrCorrupt},
		{map[string]any{marker: "keychain:v1:AAAA"}, ErrDenied}, {map[string]any{marker: true}, ErrCorrupt},
		{nil, ErrCorrupt}, {"legacy", ErrLegacy},
	} {
		if text, err := store.Open(Scope{}, tc.value); text != "" || !errors.Is(err, tc.want) {
			t.Fatalf("got %v, expected %v", err, tc.want)
		}
	}
	if _, err := (provider{}).Protect(Scope{}, rand.Text()); !errors.Is(err, ErrUnsupported) {
		t.Fatal("unsupported platform accepted a credential")
	}
}
