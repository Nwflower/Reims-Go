package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/installer"
)

func TestPrepareVMProvisionForDir_HashOnlyAndCleanup(t *testing.T) {
	dataRoot := t.TempDir()
	vmDir := filepath.Join(dataRoot, "vms", "tahoe-prov")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &App{
		cfg: &config.Config{DataRoot: dataRoot},
	}

	const secret = "ProvTestPass-2026!"
	noTools := false
	err := a.prepareVMProvisionForDir("tahoe-prov", vmDir, ProvisionRequest{
		FullName:          "Test User",
		AccountName:       "testuser",
		Password:          secret,
		Appearance:        "dark",
		SLAAccepted:       true,
		InstallGuestTools: &noTools,
	})
	if err != nil {
		t.Fatalf("prepareVMProvisionForDir: %v", err)
	}
	if !a.hasVMProvisionDir(vmDir) {
		t.Fatalf("expected hasVMProvisionDir to report true")
	}

	imgPath := installer.ProvisionImagePath(vmDir)
	raw, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatalf("read provision image: %v", err)
	}
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("provision disk image must never contain plaintext password")
	}

	// Re-running prepareVMProvisionForDir with new credentials must rebuild the
	// REIMSPROV image rather than silently keeping stale credentials on disk.
	const newSecret = "UpdatedProvPass-2026!"
	if err := a.prepareVMProvisionForDir("tahoe-prov", vmDir, ProvisionRequest{
		FullName:          "Second User",
		AccountName:       "seconduser",
		Password:          newSecret,
		Appearance:        "light",
		SLAAccepted:       true,
		InstallGuestTools: &noTools,
	}); err != nil {
		t.Fatalf("rebuild prepareVMProvisionForDir: %v", err)
	}
	rebuilt, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatalf("read rebuilt provision image: %v", err)
	}
	if bytes.Contains(rebuilt, []byte(newSecret)) {
		t.Fatal("rebuilt provision image must never contain plaintext password")
	}
	if !bytes.Contains(rebuilt, []byte("seconduser")) {
		t.Fatal("rebuilt provision image must reflect updated account name")
	}

	if err := installer.SecureRemoveProvisionImage(vmDir); err != nil {
		t.Fatalf("SecureRemoveProvisionImage: %v", err)
	}
	if a.hasVMProvisionDir(vmDir) {
		t.Fatalf("expected hasVMProvisionDir to report false after removal")
	}
}

func TestSerialProvisionReadyMilestone(t *testing.T) {
	key, label := parseSerialMilestone(i18n.EnUS, "com.reimsgo.provision-ready: "+installer.ProvisionSerialReadyMarker)
	if key != "serial:provision_ready" {
		t.Fatalf("parseSerialMilestone key = %q, want serial:provision_ready", key)
	}
	if label == "" {
		t.Fatalf("parseSerialMilestone label should not be empty")
	}

	a := &App{}
	wantKey := vmKey("prov-ready-test-vm")
	a.recordTelemetryMilestone(wantKey, key)

	keys := a.provisionReadyVMKeys()
	found := false
	for _, k := range keys {
		if k == wantKey {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("provisionReadyVMKeys() = %v, want %q", keys, wantKey)
	}
}
