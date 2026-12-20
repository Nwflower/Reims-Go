package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hashOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func withAssets(t *testing.T, assets []asset, mirrors []string) {
	t.Helper()
	oldAssets, oldMirrors := pinnedAssets, mirrorPrefixes
	pinnedAssets = assets
	if mirrors != nil {
		mirrorPrefixes = mirrors
	}
	t.Cleanup(func() {
		pinnedAssets, mirrorPrefixes = oldAssets, oldMirrors
	})
}

func TestDataRootFromPluginData(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "plugins", "data", "opencore.assets")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := dataRootFromPluginData(dataDir)
	if err != nil {
		t.Fatalf("dataRootFromPluginData: %v", err)
	}
	if got != root {
		t.Fatalf("data root = %q, want %q", got, root)
	}
	if _, err := dataRootFromPluginData(""); err == nil {
		t.Fatal("an empty data directory must be rejected")
	}
}

func TestImportAssetMatchesThePinnedDigest(t *testing.T) {
	payload := []byte("the pinned package's bytes")
	withAssets(t, []asset{{Name: "OcBinaryData-test.zip", SHA: hashOf(payload)}}, nil)

	cache := filepath.Join(t.TempDir(), "cache", "reims-util")
	srcDir := t.TempDir()
	src := filepath.Join(srcDir, "downloaded-any-name.zip")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := importAsset(cache, src)
	if err != nil {
		t.Fatalf("importAsset: %v", err)
	}
	if name != "OcBinaryData-test.zip" {
		t.Fatalf("imported %q", name)
	}
	got, err := os.ReadFile(filepath.Join(cache, name))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("cached file mismatch: %v", err)
	}
	if status := statusFor(cache); !status.Ready {
		t.Fatalf("status after import = %+v", status)
	}

	other := filepath.Join(srcDir, "other.zip")
	if err := os.WriteFile(other, []byte("not a pinned package"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := importAsset(cache, other); err == nil {
		t.Fatal("expected an unknown package to be rejected")
	} else if !strings.Contains(err.Error(), "OcBinaryData-test.zip") {
		t.Fatalf("error %q should name the pinned package", err)
	}
}

func TestDownloadVerifiesAndFallsBackToAMirror(t *testing.T) {
	payload := []byte(strings.Repeat("opencore-", 64))
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "github unreachable", http.StatusBadGateway)
	}))
	defer failing.Close()
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer mirror.Close()

	a := asset{Name: "OpenCore-test.zip", URL: failing.URL + "/pkg.zip", SHA: hashOf(payload)}
	withAssets(t, []asset{a}, []string{mirror.URL + "/"})
	cache := filepath.Join(t.TempDir(), "cache", "reims-util")

	if err := download(context.Background(), cache, a, true); err != nil {
		t.Fatalf("download: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(cache, a.Name))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("downloaded file mismatch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, a.Name) + ".part"); !os.IsNotExist(err) {
		t.Fatal("no partial file may remain")
	}
}

func TestDownloadRejectsAWrongDigest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("corrupted"))
	}))
	defer srv.Close()

	a := asset{Name: "OpenCore-test.zip", URL: srv.URL, SHA: hashOf([]byte("expected"))}
	withAssets(t, []asset{a}, nil)
	cache := filepath.Join(t.TempDir(), "cache", "reims-util")
	if err := download(context.Background(), cache, a, false); err == nil {
		t.Fatal("expected a digest mismatch")
	}
	if _, err := os.Stat(filepath.Join(cache, a.Name)); !os.IsNotExist(err) {
		t.Fatal("a rejected package must not be cached")
	}
}

func TestStatusListsEveryPinnedPackage(t *testing.T) {
	withAssets(t, []asset{
		{Name: "a.zip", SHA: hashOf([]byte("a"))},
		{Name: "b.zip", SHA: hashOf([]byte("b"))},
	}, nil)
	cache := filepath.Join(t.TempDir(), "cache", "reims-util")
	status := statusFor(cache)
	if status.Ready || len(status.Missing) != 2 || len(status.Packages) != 2 {
		t.Fatalf("status = %+v", status)
	}
}
