package app

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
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
		FullName:    "Test User",
		AccountName: "testuser",
		Password:    secret,
		Appearance:  "dark",
		SLAAccepted: true,
	})
	if err != nil {
		t.Fatalf("prepareVMProvisionForDir: %v", err)
	}
	if _, ok, err := guesttools.ReadVMConfigStrict(vmDir); err != nil || ok {
		t.Fatal("omitted choice generated credentials", err)
	}
	if err := guesttools.ValidateProvision(installer.ProvisionImagePath(vmDir), false); err != nil {
		t.Fatal(err)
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

func TestGuestToolsProvisionPolicyAndEndpoint(t *testing.T) {
	dir := t.TempDir()
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	defer a.stopGuestTools()
	prefs, err := guesttools.Preferences(dir, "mac")
	if err != nil {
		t.Fatal(err)
	}
	if err := guesttools.SaveVMConfig(dir, prefs); err != nil {
		t.Fatal(err)
	}
	req := ProvisionRequest{FullName: "Test User", AccountName: "testuser", Password: "example", SLAAccepted: true, Appearance: "auto", InstallGuestTools: new(true)}
	if err := a.prepareVMProvisionForDir("mac", dir, req); err != nil {
		t.Fatal(err)
	}
	path := installer.ProvisionImagePath(dir)
	c, ok := guesttools.ReadVMConfig(dir)
	if !ok || c.Token == "" || c.InstalledPort == 0 || a.guestTools.Port() != 0 {
		t.Fatal("invalid offline staging")
	}
	if err := guesttools.ValidateProvision(path, true); err != nil {
		t.Fatal(err)
	}
	if err := guesttools.ValidateProvision(path, false); err == nil {
		t.Fatal("disabled plugin accepted tools")
	}
	for _, mode := range []string{"generation", "port", "disabled"} {
		stale := c
		switch mode {
		case "generation":
			stale.PolicyGen++
		case "port":
			stale.InstalledPort++
		case "disabled":
			stale.SetIntegration(false)
		}
		if err := guesttools.SaveVMConfig(dir, stale); err != nil {
			t.Fatal(err)
		}
		if err := guesttools.ValidateProvision(path, true); err == nil {
			t.Fatal("accepted stale media", mode)
		}
		if !installer.HasProvisionImage(dir) {
			t.Fatal("unrelated provisioning lost")
		}
	}
}
