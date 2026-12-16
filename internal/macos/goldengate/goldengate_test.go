package goldengate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestResolveGPUSelectionDualAMDPrefersDiscrete(t *testing.T) {
	igpuICD := `C:\DriverStore\igpu\amd-vulkan64.json`
	rx9070ICD := `C:\Windows\System32\DriverStore\FileRepository\amdvlk.inf_amd64_1234\amdvlk64.json`
	rep := host.Report{
		RecommendedGPU: &host.GPUInfo{
			Name:      "AMD Radeon(TM) Graphics",
			VendorID:  "1002",
			DeviceID:  "164e",
			Kind:      host.GPUIntegrated,
			Compat:    host.GPUCompatSupported,
			VulkanICD: igpuICD,
		},
		GPUs: []host.GPUInfo{
			{
				Name:      "AMD Radeon(TM) Graphics",
				VendorID:  "1002",
				DeviceID:  "164e",
				Kind:      host.GPUIntegrated,
				Compat:    host.GPUCompatSupported,
				VulkanICD: igpuICD,
			},
			{
				Name:      "AMD Radeon RX 9070 XT",
				VendorID:  "1002",
				DeviceID:  "7550",
				Kind:      host.GPUDiscrete,
				Compat:    host.GPUCompatSupported,
				VulkanICD: rx9070ICD,
			},
		},
	}

	got := resolveGPUSelection(rep, "auto")
	if got.SelectedICD != rx9070ICD {
		t.Fatalf("SelectedICD = %q, want discrete %q", got.SelectedICD, rx9070ICD)
	}
	if got.TargetVendor != "1002" {
		t.Fatalf("TargetVendor = %q, want 1002", got.TargetVendor)
	}

	got.LayerDir = `D:\Data\tools\goldengate\vulkan-layer`
	env := buildLaunchEnv([]string{"PATH=C:\\Windows", "VK_INSTANCE_LAYERS=GLOBAL_NOISE"}, `C:\Engine\bin`, got, true)
	envMap := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		envMap[k] = v
	}
	if envMap["VK_INSTANCE_LAYERS"] != amdUnifiedLayerName {
		t.Fatalf("VK_INSTANCE_LAYERS = %q, want %q", envMap["VK_INSTANCE_LAYERS"], amdUnifiedLayerName)
	}
	if envMap["VK_ADD_LAYER_PATH"] != got.LayerDir {
		t.Fatalf("VK_ADD_LAYER_PATH = %q, want %q", envMap["VK_ADD_LAYER_PATH"], got.LayerDir)
	}
	if envMap["VK_ICD_FILENAMES"] != rx9070ICD || envMap["VK_DRIVER_FILES"] != rx9070ICD {
		t.Fatalf("ICD env mismatch: %+v", envMap)
	}
	if envMap["REIMS_VGPU_LOG"] != "warn" {
		t.Fatalf("REIMS_VGPU_LOG = %q, want warn", envMap["REIMS_VGPU_LOG"])
	}
}

func TestBuildLaunchEnvOmitsAMDLayerForNVIDIA(t *testing.T) {
	sel := resolvedGPUEnv{
		TargetVendor: "10de",
		SelectedICD:  `C:\DriverStore\nv\nv-vk64.json`,
		LayerDir:     `D:\Data\tools\goldengate\vulkan-layer`,
	}
	env := buildLaunchEnv([]string{"PATH=C:\\Windows"}, `C:\Engine\bin`, sel, true)
	for _, kv := range env {
		if strings.HasPrefix(kv, "VK_INSTANCE_LAYERS=") || strings.HasPrefix(kv, "VK_ADD_LAYER_PATH=") {
			t.Fatalf("unexpected AMD layer env on NVIDIA host: %s", kv)
		}
	}
}

func writeDummyFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAdoptedLifecycleAndSafetyGates(t *testing.T) {
	tmp := t.TempDir()
	srcVM := filepath.Join(tmp, "Reims", "Virtual Machines", "macOS Golden Gate final")
	activeDisk := filepath.Join(srcVM, "disks", "current.qcow2")
	openCore := filepath.Join(srcVM, "firmware", "opencore-1.0.8", "OpenCore.img")
	fwCode := filepath.Join(srcVM, "firmware", "OVMF_CODE.fd")
	fwVars := filepath.Join(srcVM, "firmware", "OVMF_VARS.fd")
	toolsISO := filepath.Join(srcVM, "tools", "ReimsTools.iso")
	writeDummyFile(t, activeDisk, 128)
	writeDummyFile(t, openCore, 128)
	writeDummyFile(t, fwCode, 128)
	writeDummyFile(t, fwVars, 128)
	writeDummyFile(t, toolsISO, 128)

	cfgJSON, err := json.Marshal(externalManagerConfig{
		Schema:       1,
		CPUs:         8,
		MemoryMiB:    16384,
		Resolution:   "1920x1080",
		CPU:          staticCPUModel,
		MAC:          "3c:22:fb:6e:fe:74",
		ActiveDisk:   activeDisk,
		OpenCore:     openCore,
		FirmwareCode: fwCode,
		FirmwareVars: fwVars,
		Audio:        "dsound",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(srcVM, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcVM, "state", "config.json"), cfgJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	dataRoot := filepath.Join(tmp, "reims-go-data")
	drv := NewDriver(func() config.Config { return config.Config{DataRoot: dataRoot} })

	for _, forbidden := range []string{
		driver.CapSnapshot, driver.CapResize, driver.CapDiskOptimize,
		driver.CapCowClone, driver.CapOpenCore, driver.CapRecovery, driver.CapSuspend,
	} {
		if slices.Contains(drv.Capabilities(), forbidden) {
			t.Fatalf("Golden Gate driver must not advertise %q", forbidden)
		}
	}

	req := driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "golden-gate-test",
		Options: map[string]any{
			"adopt_dir":    srcVM,
			"overlay_mode": false,
		},
	}
	if err := drv.Create(context.Background(), req, nil, nil); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	info, err := drv.Show(context.Background(), "golden-gate-test")
	if err != nil {
		t.Fatalf("Show failed: %v", err)
	}
	if info.GuestOS == nil || info.GuestOS.Version != "27.2.1" {
		t.Fatalf("unexpected GuestOS: %+v", info.GuestOS)
	}
	if info.DriverData["graphics"] != "reims-vgpu" || info.DriverData["disk_controller"] != "sata" || info.DriverData["disk_actual_bytes"] != int64(128) {
		t.Fatalf("unexpected UI summary DriverData: %+v", info.DriverData)
	}
	if _, err := parseCreatePlan(map[string]any{"adopt_dir": srcVM, "import_mode": "invalid"}); err == nil {
		t.Fatal("expected error for invalid import_mode")
	}
	if _, err := parseCreatePlan(map[string]any{"install_mode": "ipsw"}); err == nil {
		t.Fatal("expected error when restore_ipsw is missing in ipsw mode")
	}

	if err := drv.Delete(context.Background(), "golden-gate-test", false, nil, nil); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	for _, mustKeep := range []string{activeDisk, openCore, fwCode, fwVars, toolsISO} {
		if _, err := os.Stat(mustKeep); err != nil {
			t.Fatalf("adopted Delete modified source file %s: %v", mustKeep, err)
		}
	}
}

func TestBuildQEMUArgsCarriesLoadBearingFlags(t *testing.T) {
	eng := rt.Installed{Dir: `C:\Engines\gg engine`}
	p := ggProfile{
		ActiveDisk:   `C:\VM Path\disks\current.qcow2`,
		OpenCore:     `C:\VM Path\firmware\OpenCore.img`,
		FirmwareCode: `C:\VM Path\firmware\OVMF_CODE.fd`,
		FirmwareVars: `C:\VM Path\firmware\OVMF_VARS.fd`,
		CPUs:         8,
		MemoryMiB:    16384,
		Resolution:   "1920x1080",
		CPUModel:     staticCPUModel,
		MAC:          "3c:22:fb:6e:fe:74",
		Audio:        "dsound",
	}
	args := buildQEMUArgs(eng, `C:\Data Root\vms\gg`, `C:\Tmp\gg.sock`, p, 54321, `C:\Data Root\tools\ReimsTools.iso`, `C:\Data Root\cache\gg-tools.img`)
	joined := strings.Join(args, " ")
	for _, needle := range []string{
		"memory-backend=ram,max-ram-below-4g=1G",
		"whpx,hyperv=off",
		"ICH9-LPC.disable_s3=1",
		"ICH9-LPC.disable_s4=1",
		"id=opencore,if=none,format=raw,snapshot=on,file=C:/VM Path/firmware/OpenCore.img",
		"hostfwd=tcp:127.0.0.1:54321-:22",
		"-device reims-graphics-pci,id=gfx,bus=pcie.0,addr=0x4,displays=1,resolution=1920x1080,",
		"-qmp unix:C:/Tmp/gg.sock,server=on,wait=off",
		"id=tools,if=none,format=raw,media=cdrom,readonly=on",
		"id=reimstools,if=none,format=raw,readonly=on,file=C:/Data Root/cache/gg-tools.img",
		"usb-storage,id=reimstools-dev,drive=reimstools,bus=xhci.0",
	} {
		if !strings.Contains(joined, needle) {
			t.Fatalf("QEMU args missing %q:\n%s", needle, joined)
		}
	}
	if strings.Contains(joined, "isa-applesmc") {
		t.Fatalf("QEMU args must omit bare isa-applesmc when SMCOSK is empty so VirtualSMC.kext stays active:\n%s", joined)
	}
	p.SMCOSK = "synthetic-test-key"
	withOSK := strings.Join(buildQEMUArgs(eng, `C:\Data Root\vms\gg`, `C:\Tmp\gg.sock`, p, 54321, "", ""), " ")
	if !strings.Contains(withOSK, "-device isa-applesmc,osk=synthetic-test-key") {
		t.Fatalf("QEMU args missing explicit isa-applesmc,osk when SMCOSK is set:\n%s", withOSK)
	}
}

func TestEnsureAMDUnifiedLayerCompilesCleanly(t *testing.T) {
	if findRustcExecutable() == "" {
		t.Skip("rustc not installed on host")
	}
	tmp := t.TempDir()
	cfg := config.Config{DataRoot: tmp}
	layerDir, err := ensureAMDUnifiedLayer(context.Background(), &cfg, "")
	if err != nil {
		t.Fatalf("ensureAMDUnifiedLayer failed: %v", err)
	}
	for _, name := range []string{"reims_amd_unified_layer.rs", "VkLayer_reims_amd_unified.json", "reims_amd_unified_layer.dll"} {
		info, err := os.Stat(filepath.Join(layerDir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("missing or empty layer artifact %s: %v", name, err)
		}
	}
}

type mockQMPExecutor struct {
	commands []string
}

func (m *mockQMPExecutor) Execute(command string, args any) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	m.commands = append(m.commands, command+" "+string(raw))
	return nil
}

func TestRequestGoldenGateShutdownSendsPowerChord(t *testing.T) {
	q := &mockQMPExecutor{}
	if err := requestGoldenGateShutdown(context.Background(), q, 0, 0); err != nil {
		t.Fatalf("requestGoldenGateShutdown failed: %v", err)
	}
	if len(q.commands) != 3 {
		t.Fatalf("commands = %v, want 3 calls (press chord, system_powerdown, release chord)", q.commands)
	}
	if !strings.HasPrefix(q.commands[0], "input-send-event ") || !strings.Contains(q.commands[0], `"down":true`) {
		t.Fatalf("first command = %s, want modifier press", q.commands[0])
	}
	if q.commands[1] != "system_powerdown null" {
		t.Fatalf("second command = %s, want system_powerdown null", q.commands[1])
	}
	if !strings.HasPrefix(q.commands[2], "input-send-event ") || !strings.Contains(q.commands[2], `"down":false`) {
		t.Fatalf("third command = %s, want modifier release", q.commands[2])
	}
}

func TestParseCreatePlanAdoptDisk(t *testing.T) {
	dir := t.TempDir()
	disk := filepath.Join(dir, "current.qcow2")
	oc := filepath.Join(dir, "OpenCore.img")
	fwCode := filepath.Join(dir, "OVMF_CODE.fd")
	fwVars := filepath.Join(dir, "OVMF_VARS.fd")
	for _, p := range []string{disk, oc, fwCode, fwVars} {
		if err := os.WriteFile(p, []byte("test"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := parseCreatePlan(map[string]any{
		"install_mode": "import",
		"adopt_disk":   disk,
		"import_mode":  "link",
	})
	if err != nil {
		t.Fatalf("parseCreatePlan(adopt_disk) failed: %v", err)
	}
	if plan.profile.ActiveDisk != disk || plan.profile.OpenCore != oc || plan.profile.ImportMode != "link" {
		t.Fatalf("unexpected plan profile: %+v", plan.profile)
	}
}

func TestEnsureAMDUnifiedLayerDownloadsWithoutRustc(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("PATH", "")

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("reims_amd_unified_layer.dll")
	if err != nil {
		t.Fatal(err)
	}
	wantDLL := []byte("MZ-amd-unified-test")
	if _, err := w.Write(wantDLL); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipBytes := buf.Bytes()
	sum := sha256.Sum256(zipBytes)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	orig := pinnedAMDUnifiedLayer
	pinnedAMDUnifiedLayer = pinnedAsset{
		Name:   "reims-amd-unified-layer-win-x64.zip",
		URL:    srv.URL + "/reims-amd-unified-layer-win-x64.zip",
		SHA256: hex.EncodeToString(sum[:]),
	}
	defer func() { pinnedAMDUnifiedLayer = orig }()

	cfg := config.Config{DataRoot: tmp}
	layerDir, err := ensureAMDUnifiedLayer(context.Background(), &cfg, "")
	if err != nil {
		t.Fatalf("ensureAMDUnifiedLayer without rustc failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(layerDir, "reims_amd_unified_layer.dll"))
	if err != nil || !bytes.Equal(got, wantDLL) {
		t.Fatalf("extracted DLL mismatch: err=%v len=%d", err, len(got))
	}
}

func TestResolveStorageDirSafety(t *testing.T) {
	regDir := t.TempDir()
	customRoot := t.TempDir()
	got, isCustom, createdNew, err := resolveStorageDir(regDir, customRoot, "gg-ssd")
	if err != nil || !isCustom || !createdNew {
		t.Fatalf("resolveStorageDir failed: got=%q custom=%v createdNew=%v err=%v", got, isCustom, createdNew, err)
	}
	want := filepath.Join(customRoot, "gg-ssd")
	if got != want {
		t.Fatalf("storageDir = %q, want %q", got, want)
	}
	// Pre-existing empty directory must report createdNew=false so failed creation never deletes it.
	_, _, createdAgain, err := resolveStorageDir(regDir, customRoot, "gg-ssd")
	if err != nil || createdAgain {
		t.Fatalf("existing storageDir should report createdNew=false: createdNew=%v err=%v", createdAgain, err)
	}
	if err := os.MkdirAll(filepath.Join(got, "disks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(got, "disks", "current.qcow2"), []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveStorageDir(regDir, customRoot, "gg-ssd"); err == nil {
		t.Fatal("expected error when destination already contains disks/current.qcow2")
	}
	// Owned custom storage directory is removed in full.
	cleanupCustomStorageDir(ggProfile{StorageDir: got, StorageOwned: true, ImportMode: "ipsw"})
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("expected owned custom storage dir %q to be removed on cleanup", got)
	}
	if _, err := os.Stat(customRoot); err != nil {
		t.Fatalf("parent customRoot should never be removed: %v", err)
	}

	// Pre-existing (unowned) custom storage directory must preserve unrelated user files on Delete.
	sharedDir := filepath.Join(customRoot, "shared-user-dir")
	vmDisk := filepath.Join(sharedDir, "disks", "current.qcow2")
	vmOC := filepath.Join(sharedDir, "firmware", "opencore-1.0.8", "OpenCore.img")
	vmVars := filepath.Join(sharedDir, "firmware", "OVMF_VARS.fd")
	userNote := filepath.Join(sharedDir, "important-user-file.txt")
	otherDisk := filepath.Join(sharedDir, "disks", "other-unrelated.txt")
	for _, p := range []string{vmDisk, vmOC, vmVars, userNote, otherDisk} {
		writeDummyFile(t, p, 32)
	}
	cleanupCustomStorageDir(ggProfile{
		StorageDir:   sharedDir,
		StorageOwned: false,
		ImportMode:   "ipsw",
		ActiveDisk:   vmDisk,
		OpenCore:     vmOC,
		FirmwareVars: vmVars,
	})
	for _, removed := range []string{vmDisk, vmOC, vmVars} {
		if _, err := os.Stat(removed); !os.IsNotExist(err) {
			t.Fatalf("expected VM artifact %q to be removed", removed)
		}
	}
	for _, kept := range []string{sharedDir, userNote, otherDisk} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected pre-existing user path %q to survive Delete: %v", kept, err)
		}
	}
}

func TestImportLocalEngineRejectsUnsafeIDAndWrongKind(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{DataRoot: filepath.Join(tmp, "data")}

	makeSrc := func(dirName, id, kind string) string {
		src := filepath.Join(tmp, dirName)
		for _, rel := range RuntimeFiles() {
			writeDummyFile(t, filepath.Join(src, filepath.FromSlash(rel)), 16)
		}
		raw, err := json.Marshal(engineManifestJSON{Schema: 1, ID: id, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "reims-engine.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return src
	}

	for _, badID := range []string{"../escape", `..\..\escape`, "a/b", `a\b`, "..", "."} {
		src := makeSrc("bad-"+strings.NewReplacer("/", "_", `\`, "_", ".", "d").Replace(badID), badID, RuntimeKind)
		if _, err := ImportLocalEngine(context.Background(), cfg, src); err == nil {
			t.Fatalf("ImportLocalEngine accepted unsafe engine ID %q", badID)
		}
	}

	wrongKind := makeSrc("wrong-kind", "valid-id-1", "stambha-hosted")
	if _, err := ImportLocalEngine(context.Background(), cfg, wrongKind); err == nil {
		t.Fatal("ImportLocalEngine accepted non-golden-gate engine kind")
	}

	valid := makeSrc("good", "gg-engine-test-1", RuntimeKind)
	inst, err := ImportLocalEngine(context.Background(), cfg, valid)
	if err != nil {
		t.Fatalf("ImportLocalEngine failed on valid engine: %v", err)
	}
	if inst.Commit != "gg-engine-test-1" {
		t.Fatalf("Commit = %q, want gg-engine-test-1", inst.Commit)
	}
}

func TestCreateExistingVMNeverDeletesExistingData(t *testing.T) {
	dataRoot := t.TempDir()
	drv := NewDriver(func() config.Config { return config.Config{DataRoot: dataRoot} })

	// Pre-create an existing Golden Gate VM with a sentinel disk.
	existingDir := filepath.Join(ggRoot(config.Config{DataRoot: dataRoot}), "existing-gg")
	if err := os.MkdirAll(filepath.Join(existingDir, "disks"), 0o755); err != nil {
		t.Fatal(err)
	}
	profilePath := filepath.Join(existingDir, profileFile)
	diskPath := filepath.Join(existingDir, "disks", "current.qcow2")
	if err := os.WriteFile(profilePath, []byte(`{"active_disk":"keep"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath, []byte("precious-vm-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Build a minimal valid .ipsw ZIP containing Restore.plist so ValidateCreate passes.
	ipswPath := filepath.Join(t.TempDir(), "macOS27.ipsw")
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	zf, err := zw.Create("Restore.plist")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = zf.Write([]byte("<plist/>"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ipswPath, zipBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// Duplicate IPSW creation must fail with "already exists" WITHOUT deleting existingDir.
	err = drv.Create(context.Background(), driver.CreateRequest{
		Name: "existing-gg",
		Options: map[string]any{
			"install_mode": "ipsw",
			"restore_ipsw": ipswPath,
			"memory":       "16G",
			"cpus":         8,
		},
	}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected already-exists error, got: %v", err)
	}
	if got, rerr := os.ReadFile(diskPath); rerr != nil || string(got) != "precious-vm-data" {
		t.Fatalf("existing VM disk was damaged or deleted: err=%v content=%q", rerr, string(got))
	}
	if _, serr := os.Stat(profilePath); serr != nil {
		t.Fatalf("existing VM profile was deleted: %v", serr)
	}

	// Brand-new VM whose build fails (canceled context) MUST clean up its own new folders,
	// while a pre-existing custom storage folder must stay intact.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	customRoot := t.TempDir()
	preExistingCustom := filepath.Join(customRoot, "brand-new-pre")
	if err := os.MkdirAll(preExistingCustom, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(preExistingCustom, "user-note.txt")
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = drv.Create(canceledCtx, driver.CreateRequest{
		Name: "brand-new-pre",
		Options: map[string]any{
			"install_mode": "ipsw",
			"restore_ipsw": ipswPath,
			"vm_dir":       customRoot,
			"memory":       "16G",
			"cpus":         8,
		},
	}, nil, nil)
	if err == nil {
		t.Fatal("expected IPSW build failure on canceled context")
	}
	// Newly created registration dir is cleaned up.
	if _, serr := os.Stat(filepath.Join(ggRoot(config.Config{DataRoot: dataRoot}), "brand-new-pre")); !os.IsNotExist(serr) {
		t.Fatalf("expected newly created failed VM registration dir to be removed, stat err=%v", serr)
	}
	// Pre-existing custom storage dir and its user file are untouched.
	if got, rerr := os.ReadFile(sentinel); rerr != nil || string(got) != "keep-me" {
		t.Fatalf("pre-existing custom storage folder was deleted: err=%v content=%q", rerr, string(got))
	}

	// Newly created custom storage dir IS cleaned up on failed creation.
	err = drv.Create(canceledCtx, driver.CreateRequest{
		Name: "brand-new-clean",
		Options: map[string]any{
			"install_mode": "ipsw",
			"restore_ipsw": ipswPath,
			"vm_dir":       customRoot,
			"memory":       "16G",
			"cpus":         8,
		},
	}, nil, nil)
	if err == nil {
		t.Fatal("expected IPSW build failure on canceled context")
	}
	if _, serr := os.Stat(filepath.Join(customRoot, "brand-new-clean")); !os.IsNotExist(serr) {
		t.Fatalf("expected newly created failed custom storage dir to be removed, stat err=%v", serr)
	}
}

func TestGoldenGateGuestToolsHooksAndTweaks(t *testing.T) {
	if s := TweaksCommandScript(); !strings.Contains(s, "METAL_ERROR_MODE") || !strings.Contains(s, "pmset -a sleep 0") {
		t.Fatalf("TweaksCommandScript missing expected tweaks:\n%s", s)
	}
	drv := NewDriver(func() config.Config { return config.Config{DataRoot: t.TempDir()} })
	var builtName, builtDir string
	drv.SetGuestToolsHooks(GuestToolsHooks{
		BuildImage: func(name, dir string) error {
			builtName, builtDir = name, dir
			return nil
		},
		ImagePath: func(name string) string { return `C:\Cache\` + name + `-tools.img` },
	})
	imgPath, warn := drv.prepareGuestToolsForStart(`D:\vms\gg`, "gg-vm", true)
	if warn != "" || imgPath != `C:\Cache\gg-vm-tools.img` || builtName != "gg-vm" || builtDir != `D:\vms\gg` {
		t.Fatalf("mountDisk=true: got img=%q warn=%q built=(%q,%q)", imgPath, warn, builtName, builtDir)
	}
	noImg, warn := drv.prepareGuestToolsForStart(`D:\vms\gg`, "gg-vm", false)
	if warn != "" || noImg != "" {
		t.Fatalf("mountDisk=false: got img=%q warn=%q", noImg, warn)
	}
}
