package arm64driver

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureAmbrosiaFirmwareDownloadVerifyAndCache(t *testing.T) {
	imgBytes := []byte("AMBROSIA-FAKE-FIRMWARE-PAYLOAD")
	imgSHA := sha256HexBytes(imgBytes)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("ambrosia-" + AmbrosiaVersion + "/ambrosia.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(imgBytes); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := zipBuf.Bytes()
	zipSHA := sha256HexBytes(zipBytes)

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	path, err := ensureAmbrosiaFirmwareFrom(t.Context(), cacheDir, srv.Client(), srv.URL+"/ambrosia.zip", zipSHA, imgSHA)
	if err != nil {
		t.Fatalf("first download: %v", err)
	}
	if hits != 1 {
		t.Fatalf("hits = %d, want 1", hits)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, imgBytes) {
		t.Fatalf("cached firmware mismatch")
	}

	// Second call hits verified cache without touching HTTP.
	path2, err := ensureAmbrosiaFirmwareFrom(t.Context(), cacheDir, srv.Client(), srv.URL+"/ambrosia.zip", zipSHA, imgSHA)
	if err != nil || path2 != path || hits != 1 {
		t.Fatalf("second call = (%q, %v, hits=%d), want cached", path2, err, hits)
	}

	// Mismatched SHA fails closed.
	if _, err := ensureAmbrosiaFirmwareFrom(t.Context(), t.TempDir(), srv.Client(), srv.URL+"/ambrosia.zip", strings.Repeat("0", 64), imgSHA); err == nil {
		t.Fatal("accepted bad zip SHA-256")
	}
}

func TestAssembleAmbrosiaBundles(t *testing.T) {
	vmDir := t.TempDir()
	restorePlist := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
	<key>Kernel</key>
	<dict>
		<key>Patch</key>
		<array>
			<dict><key>Identifier</key><string>restore.anchor</string></dict>
		</array>
	</dict>
</dict></plist>`)
	if err := os.WriteFile(filepath.Join(vmDir, "config.cpio"), PackNewcCPIO([]CPIOEntry{{
		Name: "config.plist", Data: restorePlist, Mode: 0o100644,
	}}), 0o600); err != nil {
		t.Fatal(err)
	}

	assetsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(assetsDir, "ReimsGraphics.elf"), []byte("ELF"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kext := range []string{"Graft-arm64e.kext", "ReimsGraphics.kext", "RgfxGate.kext"} {
		binDir := filepath.Join(assetsDir, kext, "Contents", "MacOS")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "bin"), []byte("macho"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	basePath, fullPath, err := AssembleAmbrosiaBundles(vmDir, assetsDir)
	if err != nil {
		t.Fatalf("AssembleAmbrosiaBundles: %v", err)
	}
	if filepath.Base(basePath) != ambrosiaConfigBase || filepath.Base(fullPath) != ambrosiaConfigFull {
		t.Fatalf("unexpected bundle paths: base=%q full=%q", basePath, fullPath)
	}

	baseRaw, _ := os.ReadFile(basePath)
	baseFiles, err := ReadNewcCPIO(baseRaw)
	if err != nil {
		t.Fatalf("ReadNewcCPIO base: %v", err)
	}
	basePlist := string(baseFiles["config.plist"])
	if !strings.Contains(basePlist, "restore.anchor") || !strings.Contains(basePlist, "com.apple.kernel") {
		t.Fatalf("base plist missing merged patches:\n%s", basePlist)
	}

	fullRaw, _ := os.ReadFile(fullPath)
	fullFiles, err := ReadNewcCPIO(fullRaw)
	if err != nil {
		t.Fatalf("ReadNewcCPIO full: %v", err)
	}
	for _, want := range []string{
		"config.plist",
		"Drivers/ReimsGraphics.elf",
		"Kexts/Graft.kext/Contents/MacOS/bin",
		"Kexts/ReimsGraphics.kext/Contents/MacOS/bin",
		"Kexts/RgfxGate.kext/Contents/MacOS/bin",
	} {
		if _, ok := fullFiles[want]; !ok {
			t.Fatalf("Config-full.cpio missing %q", want)
		}
	}
	fullPlist := string(fullFiles["config.plist"])
	if !strings.Contains(fullPlist, "reims-display0") || !strings.Contains(fullPlist, "restore.anchor") {
		t.Fatalf("full plist missing expected sections:\n%s", fullPlist)
	}
}
