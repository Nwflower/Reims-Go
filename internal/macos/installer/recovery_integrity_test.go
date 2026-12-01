package installer

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSignedRecoveryIntegrity(t *testing.T) {
	payload := []byte("synthetic recovery image")
	digestOnly := buildCNKLBytes(payload, 16)
	digest := sha256.Sum256(digestOnly)
	if _, err := parseSignedRecoveryChunklist(append(bytes.Clone(digestOnly), digest[:]...)); err == nil {
		t.Fatal("accepted chunklist without an Apple signature")
	}
	if appleRecoveryKey.N.BitLen() != 2048 {
		t.Fatal("unexpected Apple public key length")
	}

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signed := bytes.Clone(digestOnly)
	signed[10] = 1
	digest = sha256.Sum256(signed)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(sig)
	signed = append(signed, sig...)
	cl, err := verifySignedRecoveryChunklist(signed, &key.PublicKey)
	if err != nil {
		t.Fatalf("rejected valid signature: %v", err)
	}
	if _, err := parseSignedRecoveryChunklist(signed); err == nil {
		t.Fatal("accepted a recovery chunklist signed by a different key")
	}
	signed[45] ^= 1
	if _, err := verifySignedRecoveryChunklist(signed, &key.PublicKey); err == nil {
		t.Fatal("accepted modified signed chunklist")
	}

	image := filepath.Join(t.TempDir(), "test.part")
	if err := os.WriteFile(image, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRecoveryImage(t.Context(), image, cl); err != nil {
		t.Fatalf("valid image: %v", err)
	}
	payload[0] ^= 1
	if err := os.WriteFile(image, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyRecoveryImage(t.Context(), image, cl); err == nil {
		t.Fatal("accepted damaged image of the correct size")
	}
}

func TestAppleRecoveryAssetURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"http://oscdn.apple.com/recovery.dmg":              true,
		"https://updates.cdn-apple.com/recovery.chunklist": true,
		"http://updates.cdn-apple.com/recovery.chunklist":  false,
		"http://oscdn.apple.com.example/recovery.dmg":      false,
		"http://oscdn.apple.com:8080/recovery.dmg":         false,
		"http://user@oscdn.apple.com/recovery.dmg":         false,
	} {
		if got := appleRecoveryAssetURL(raw); got != want {
			t.Errorf("appleRecoveryAssetURL(%q) = %v, want %v", raw, got, want)
		}
	}
}
