package secretstore

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func TestNativeDPAPICompatibility(t *testing.T) {
	text := rand.Text()
	data, err := protectSecretBytes(Scope{}, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	legacy := "dpapi:v1:" + base64.StdEncoding.EncodeToString(data)
	if got, err := Native().Open(Scope{}, legacy); err != nil || got != text {
		t.Fatalf("legacy credential failed: %v", err)
	}
	value, err := Native().Protect(Scope{}, text)
	if err != nil {
		t.Fatal(err)
	}
	encoded, ok := value.(string)
	if !ok || !strings.HasPrefix(encoded, "dpapi:v1:") {
		t.Fatal("incompatible DPAPI format")
	}
	data, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "dpapi:v1:"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := unprotectSecretBytes(Scope{}, data); err != nil || string(got) != text {
		t.Fatalf("downgrade failed: %v", err)
	}
}
