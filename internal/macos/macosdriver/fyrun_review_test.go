package macosdriver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
)

func runFakeWirelessHub() int {
	fmt.Println(`{"event":"ready"}`)
	// Flood >256 KiB of post-ready events; if the parent fails to drain stdout,
	// this blocks on the pipe buffer and never reaches stdin "quit".
	line := `{"event":"frame","payload":"` + strings.Repeat("x", 1024) + `"}`
	for range 300 {
		fmt.Println(line)
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "quit" {
			if marker := os.Getenv("REIMS_TEST_WIRELESS_HUB_CLEAN"); marker != "" {
				_ = os.WriteFile(marker, []byte("clean"), 0o600)
			}
			return 0
		}
	}
	return 1
}

func TestRemoveLockedVMDirDeletesPayloadUnderLockAndProtectsPostUnlockFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vm")
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"vm.toml", "disk.qcow2", filepath.Join("logs", "fyrun.log")} {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	release, err := reims.LockVMDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkedUnderLock := false
	if err := removeLockedVMDir(dir, func() {
		checkedUnderLock = true
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			t.Fatalf("ReadDir before unlock: %v", rerr)
		}
		if len(entries) != 1 || entries[0].Name() != vmOperationLockFile {
			t.Fatalf("expected only lock file remaining before unlock, got %v", entries)
		}
		release()
	}); err != nil {
		t.Fatalf("removeLockedVMDir: %v", err)
	}
	if !checkedUnderLock {
		t.Fatal("release callback was not invoked")
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected dir removed, stat err = %v", err)
	}

	// Verify a concurrent file appearing after unlock is never recursively wiped.
	dir2 := filepath.Join(t.TempDir(), "vm-race")
	if err := os.MkdirAll(dir2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "vm.toml"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	release2, err := reims.LockVMDirectory(dir2)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dir2, "recreated.txt")
	err = removeLockedVMDir(dir2, func() {
		release2()
		_ = os.WriteFile(sentinel, []byte("new-vm"), 0o600)
	})
	if err == nil {
		t.Fatal("expected non-empty dir error when file created after unlock")
	}
	if raw, rerr := os.ReadFile(sentinel); rerr != nil || string(raw) != "new-vm" {
		t.Fatalf("post-unlock file was wiped or missing: %q (%v)", raw, rerr)
	}
}

func TestValidateSetFyRunReportsMissingOrCorruptVM(t *testing.T) {
	d, dir := newFyDriver(t)
	if issues := d.ValidateSet(t.Context(), driver.SetRequest{Name: "missing-vm", Changes: map[string]any{"cpus": 4}}); len(issues) == 0 {
		t.Fatal("expected validation issue for missing FyRun VM")
	}
	if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte("not = [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if issues := d.ValidateSet(t.Context(), driver.SetRequest{Name: "mac", Changes: map[string]any{"cpus": 4}}); len(issues) == 0 {
		t.Fatal("expected validation issue for corrupt FyRun vm.toml")
	}
}

func TestApplyFyRunNetworkConfigAtomicOnRecordFailure(t *testing.T) {
	d, dir := newFyDriver(t)
	cfg := d.getConfig()
	// Block SaveNetworkRecord by placing a directory at the network record path.
	recordPath := filepath.Join(dir, reims.NetworkRecordFile)
	if err := os.Mkdir(recordPath, 0o700); err != nil {
		t.Fatal(err)
	}
	err := ApplyFyRunNetworkConfig(t.Context(), cfg.DataRoot, dir, "bridge", "{11111111-2222-3333-4444-555555555555}", nil)
	if err == nil {
		t.Fatal("expected ApplyFyRunNetworkConfig to fail when network record cannot be written")
	}
	doc, rerr := registry.ReadVMConfig(dir)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if doc.Table("network")["enabled"] != true || fyInt(doc.Table("network")["ssh_port"]) != 2201 {
		t.Fatalf("vm.toml was half-committed despite SaveNetworkRecord error: %#v", doc.Table("network"))
	}
}

func TestFinishFyInstallAvoidsHalfCommitAndWipesProvisionOutsideRegistryLock(t *testing.T) {
	d, dir := newFyDriver(t)
	// Missing FyRun runtime with active recovery marker must fail before touching vm.toml or provision image.
	if err := d.store().UpdateVMConfig(t.Context(), dir, func(doc registry.VMConfig) error {
		doc.Table("q35")["installer"] = "installer.img"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	startprep.WriteRecoveryMarker(dir, "on")
	provPath := installer.ProvisionImagePath(dir)
	if err := os.WriteFile(provPath, []byte("secret-prov"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.finishFyInstall(t.Context(), "mac"); err == nil {
		t.Fatal("expected finishFyInstall error when FyRun runtime is missing for active recovery marker")
	}
	doc, err := registry.ReadVMConfig(dir)
	if err != nil || doc.Table("q35")["installer"] != "installer.img" {
		t.Fatalf("vm.toml mutated on failed finishFyInstall: %#v (%v)", doc, err)
	}
	if _, err := os.Stat(provPath); err != nil {
		t.Fatalf("provision image removed on failed finishFyInstall: %v", err)
	}

	// Clearing recovery marker lets finishFyInstall succeed without FyRun runtime,
	// ejecting installer and wiping provision image under only the per-VM lock.
	startprep.WriteRecoveryMarker(dir, "")
	res, err := d.finishFyInstall(t.Context(), "mac")
	if err != nil {
		t.Fatalf("finishFyInstall: %v", err)
	}
	if res["installer_ejected"] != true || res["provision_wiped"] != true {
		t.Fatalf("unexpected finishFyInstall result: %#v", res)
	}
	doc, err = registry.ReadVMConfig(dir)
	if err != nil || doc.Table("q35")["installer"] != nil {
		t.Fatalf("installer not ejected: %#v (%v)", doc, err)
	}
	if _, err := os.Stat(provPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("provision image still exists after finishFyInstall: %v", err)
	}
}

func TestCreateFyOverlayRejectsSourceMutationAndSSHPortCollision(t *testing.T) {
	d, dir := newFyDriver(t)
	cfg := d.getConfig()
	diskPath := filepath.Join(dir, "disk.qcow2")
	if err := os.WriteFile(diskPath, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	img := fyrun.ImgClient{Exe: "nonexistent-fyrun"}

	// Case 1: source CPUs changed after initial snapshot.
	opts := reims.CreateOpts{Name: "clone-a", Disk: diskPath, CPUs: 8, Memory: "8G", DiskController: "nvme", SSHPort: 2202}
	if rel, err := d.createFyOverlay(t.Context(), img, stage, "mac", opts, nil); err == nil {
		rel()
		t.Fatal("expected error when source CPUs changed during clone preparation")
	}

	// Case 2: another registered VM already holds o.SSHPort.
	otherDir := filepath.Join(cfg.DataRoot, "other")
	if err := os.Mkdir(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	otherDoc, err := initialFyConfig(reims.CreateOpts{Name: "other", CPUs: 4, Memory: "8G", DiskController: "nvme", SSHPort: 2202})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store().CreateVMConfig(t.Context(), otherDir, otherDoc); err != nil {
		t.Fatal(err)
	}
	reg := &registry.Registry{VMs: []registry.Entry{
		{Name: "mac", Dir: dir},
		{Name: "other", Dir: otherDir},
		{Name: "clone-a", Dir: filepath.Join(cfg.DataRoot, "clone-a")},
	}}
	optsMatch := reims.CreateOpts{Name: "clone-a", Disk: diskPath, CPUs: 4, Memory: "8G", DiskController: "nvme", SSHPort: 2202}
	if rel, err := d.createFyOverlay(t.Context(), img, stage, "mac", optsMatch, reg); err == nil || !strings.Contains(err.Error(), "2202") {
		if rel != nil {
			rel()
		}
		t.Fatalf("expected SSH port collision error, got %v", err)
	}
}

func TestStartFyRunWirelessHubDrainsStdoutAfterReady(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cleanMarker := filepath.Join(t.TempDir(), "hub-clean")
	t.Setenv("REIMS_TEST_WIRELESS_HUB", "1")
	t.Setenv("REIMS_TEST_WIRELESS_HUB_CLEAN", cleanMarker)
	vmDir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ep, cleanup, err := StartFyRunWirelessHub(ctx, exe, vmDir)
	if err != nil || ep == "" {
		t.Fatalf("StartFyRunWirelessHub = (%q, %v)", ep, err)
	}
	start := time.Now()
	cleanup()
	if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
		t.Fatalf("wireless hub did not drain stdout and exit cleanly on quit (took %s)", elapsed)
	}
	if _, err := os.Stat(cleanMarker); err != nil {
		t.Fatalf("wireless hub was killed instead of receiving quit after stdout flood: %v", err)
	}
}

func TestCloneFyRunSkipsOfflineEntryAndFailsClosedOnCorruptConfig(t *testing.T) {
	d, dir := newFyDriver(t)
	cfg := d.getConfig()
	if err := os.WriteFile(filepath.Join(dir, "disk.qcow2"), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Register a live VM on port 2202 and an offline/missing VM directory.
	liveDir := filepath.Join(cfg.DataRoot, "live-other")
	if err := os.Mkdir(liveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	liveDoc, err := initialFyConfig(reims.CreateOpts{Name: "live-other", CPUs: 4, Memory: "8G", DiskController: "nvme", SSHPort: 2202})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store().CreateVMConfig(t.Context(), liveDir, liveDoc); err != nil {
		t.Fatal(err)
	}
	if err := d.store().RegisterVM(t.Context(), "live-other", liveDir); err != nil {
		t.Fatal(err)
	}
	offlineDir := filepath.Join(cfg.DataRoot, "offline-drive-unplugged")
	if err := d.store().RegisterVM(t.Context(), "offline-vm", offlineDir); err != nil {
		t.Fatal(err)
	}

	entries, err := d.store().ListRegistered()
	if err != nil {
		t.Fatal(err)
	}
	reserved, err := collectFyReservedSSHPorts(entries)
	if err != nil {
		t.Fatalf("collectFyReservedSSHPorts with offline entry failed: %v", err)
	}
	if !reserved[2201] || !reserved[2202] {
		t.Fatalf("reserved ports = %v, want 2201 and 2202 preserved", reserved)
	}

	// End-to-end cloneFyRun must pass SSH port collection despite offline-vm (reaching missing FyRun runtime error).
	err = d.cloneFyRun(t.Context(), "mac", "mac-clone", nil)
	if err == nil || strings.Contains(err.Error(), "offline-vm") || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cloneFyRun with offline entry = %v, want runtime error past port scan", err)
	}

	// Corrupt vm.toml in another registered VM must fail closed instead of risking SSH port collision.
	corruptDir := filepath.Join(cfg.DataRoot, "corrupt-vm")
	if err := os.Mkdir(corruptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "vm.toml"), []byte("broken = ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.store().RegisterVM(t.Context(), "corrupt-vm", corruptDir); err != nil {
		t.Fatal(err)
	}
	if _, err := collectFyReservedSSHPorts(append(entries, registry.Entry{Name: "corrupt-vm", Dir: corruptDir})); err == nil || !strings.Contains(err.Error(), "corrupt-vm") {
		t.Fatalf("collectFyReservedSSHPorts with corrupt vm.toml = %v, want fail-closed error", err)
	}

	// createFyOverlay must also fail closed on corrupt vm.toml while skipping offline entries.
	stage := t.TempDir()
	img := fyrun.ImgClient{Exe: "nonexistent-fyrun"}
	opts := reims.CreateOpts{Name: "clone-b", Disk: filepath.Join(dir, "disk.qcow2"), CPUs: 4, Memory: "8G", DiskController: "nvme", SSHPort: 2203}
	reg := &registry.Registry{VMs: []registry.Entry{
		{Name: "mac", Dir: dir},
		{Name: "offline-vm", Dir: offlineDir},
		{Name: "corrupt-vm", Dir: corruptDir},
	}}
	if rel, err := d.createFyOverlay(t.Context(), img, stage, "mac", opts, reg); err == nil || !strings.Contains(err.Error(), "corrupt-vm") {
		if rel != nil {
			rel()
		}
		t.Fatalf("createFyOverlay with corrupt vm.toml = %v, want fail-closed error", err)
	}
}
