package stambhadriver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompleteRestoreRequiresCurrentQualifiedInstall(t *testing.T) {
	const complete = "INSTALL protocol complete; restart into recoveryOS (Stela)\n"
	const degraded = "DEVELOPMENT INSTALL protocol complete; TSS enabled, FDR offline/unprovisioned; installed boot remains unqualified\n"
	dir := t.TempDir()
	serial := filepath.Join(dir, "serial.log")
	profile := stambhaProfile{
		USBImage: "installer.raw",
		Restore:  &stambhaInstall{BootVolume: "installed-boot", Started: true, LogOffset: int64(len(complete))},
	}
	if err := os.WriteFile(serial, []byte(complete+degraded), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := completeRestore(dir, &profile); err == nil || profile.Restore == nil {
		t.Fatal("old or unqualified installer result must not change boot media")
	}
	if err := os.WriteFile(serial, []byte(complete+"DeviceAuth get SCRT failed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := completeRestore(dir, &profile); err == nil || !strings.Contains(err.Error(), "FDR DeviceAuth") {
		t.Fatalf("device provisioning failure = %v", err)
	}
	if err := os.WriteFile(serial, []byte(complete+complete), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := completeRestore(dir, &profile); err != nil {
		t.Fatal(err)
	}
	stored, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stored.USBImage != "" || stored.Restore != nil || stored.BootVolume != "installed-boot" || !stored.GuestNet {
		t.Fatalf("unexpected first-boot profile: %+v", stored)
	}
}

func TestCompleteRestoreDevelopmentOptIn(t *testing.T) {
	const complete = stockRestoreCompleteMarker + "\n"
	const degraded = developmentRestoreCompleteMarker + "\n"
	dir := t.TempDir()
	serial := filepath.Join(dir, "serial.log")
	if err := os.WriteFile(serial, []byte(degraded), 0o600); err != nil {
		t.Fatal(err)
	}

	stock := stambhaProfile{
		USBImage: "installer.raw",
		Disk:     "system.raw",
		Restore:  &stambhaInstall{BootVolume: "installed-boot"},
	}
	if err := beginRestore(dir, &stock); err != nil {
		t.Fatal(err)
	}
	persistedStock, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serial, []byte(degraded+degraded), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := completeRestore(dir, &persistedStock); err == nil || persistedStock.Restore == nil || persistedStock.BootVolume != "" {
		t.Fatal("development installer marker must not switch boot media without persisted opt-in")
	}

	optIn := stambhaProfile{
		USBImage: "installer.raw",
		Disk:     "system.raw",
		Restore:  &stambhaInstall{BootVolume: "installed-boot", DevelopmentRestore: true},
	}
	if err := beginRestore(dir, &optIn); err != nil {
		t.Fatal(err)
	}
	persistedOptIn, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if persistedOptIn.Restore == nil || !persistedOptIn.Restore.DevelopmentRestore {
		t.Fatalf("expected persisted development restore opt-in: %+v", persistedOptIn.Restore)
	}
	if err := completeRestore(dir, &persistedOptIn); err == nil || persistedOptIn.Restore == nil {
		t.Fatal("prior attempt before log offset must not complete restore")
	}
	if err := os.WriteFile(serial, []byte(degraded+degraded+complete), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := completeRestore(dir, &persistedOptIn); err == nil || persistedOptIn.Restore == nil {
		t.Fatal("stock completion marker must not satisfy development restore opt-in")
	}
	if err := os.WriteFile(serial, []byte(degraded+degraded+"DeviceAuth get SCRT failed\n"+degraded), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := completeRestore(dir, &persistedOptIn); err != nil {
		t.Fatal(err)
	}

	stored, err := readStambhaProfile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Disk != "system.raw" || stored.BootVolume != "installed-boot" || stored.USBImage != "" || stored.Restore != nil || !stored.GuestNet {
		t.Fatalf("unexpected development first-boot profile: %+v", stored)
	}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "development_restore") {
		t.Fatalf("creation-only option leaked into ready profile: %s", raw)
	}
}
