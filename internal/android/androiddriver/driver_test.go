package androiddriver

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
)

type mockVMMProc struct {
	inW  io.WriteCloser
	outR io.ReadCloser
	errR io.ReadCloser
	done chan struct{}
}

func (p *mockVMMProc) Stdin() io.WriteCloser { return p.inW }
func (p *mockVMMProc) Stdout() io.ReadCloser { return p.outR }
func (p *mockVMMProc) Stderr() io.ReadCloser { return p.errR }
func (p *mockVMMProc) PID() int              { return 9001 }
func (p *mockVMMProc) Wait() (int, error)    { <-p.done; return 0, nil }
func (p *mockVMMProc) Kill() error           { return p.inW.Close() }

type mockLauncher struct {
	mu          sync.Mutex
	launchCount atomic.Int32
	launchDelay time.Duration
	lastArgs    []string
}

func (m *mockLauncher) Launch(_ context.Context, _ string, args []string) (vmmdriver.Process, error) {
	m.launchCount.Add(1)
	if m.launchDelay > 0 {
		time.Sleep(m.launchDelay)
	}
	m.mu.Lock()
	m.lastArgs = append([]string(nil), args...)
	m.mu.Unlock()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	done := make(chan struct{})

	go func() {
		defer close(done)
		defer outW.Close()
		defer errW.Close()
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":9001,"forwards":[{"host":"127.0.0.1:15555","guest":5555,"proto":"tcp"}]}`+"\n")
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var req struct {
				ID     uint64          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				continue
			}
			switch req.Method {
			case "display.info":
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"width": 1280, "height": 768, "active": true, "frame_count": 100}})
				_, _ = outW.Write(append(b, '\n'))
			case "display.screenshot":
				var p struct {
					Path string `json:"path"`
				}
				_ = json.Unmarshal(req.Params, &p)
				_ = os.WriteFile(p.Path, []byte("PNG"), 0o644)
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true, "path": p.Path, "bytes": 3}})
				_, _ = outW.Write(append(b, '\n'))
			case "input.pointer", "input.key":
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
				_, _ = outW.Write(append(b, '\n'))
			case "shutdown":
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": map[string]any{"ok": true}})
				_, _ = outW.Write(append(b, '\n'))
				return
			}
		}
	}()
	return &mockVMMProc{inW: inW, outR: outR, errR: errR, done: done}, nil
}

func TestAndroidDriverLifecycleSparseDiskConsoleAndADBEndpoint(t *testing.T) {
	dataRoot := t.TempDir()
	ovmfDir := filepath.Join(dataRoot, "images", "ovmf-debian")
	if err := os.MkdirAll(ovmfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fwCode := filepath.Join(ovmfDir, "OVMF_CODE_4M.fd")
	fwVars := filepath.Join(ovmfDir, "OVMF_VARS_4M.fd")
	iso := filepath.Join(dataRoot, "Bliss-v16-x86_64.iso")
	for _, f := range []string{fwCode, fwVars} {
		if err := os.WriteFile(f, []byte("test-data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFakeISO9660(t, iso, "BLISS_OS_X86_64")

	ml := &mockLauncher{}
	drv := Options{
		DataRoot: func() string { return dataRoot },
		Launcher: ml,
	}.NewDriver()
	defer drv.Close()

	if cd, ok := driver.DriverServesConsole(drv); !ok || cd == nil {
		t.Fatalf("expected androiddriver to satisfy DriverServesConsole")
	}

	ctx := context.Background()
	plan, err := drv.CreatePlan(ctx, driver.CreatePlanInput{
		Host:       host.Report{WHPX: host.WHPXReady, LogicalCPUs: 8, TotalRAMGB: 32},
		SourceMode: "uefi-iso",
		Distro:     "blissos",
	})
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	if !plan.HostReady {
		t.Fatalf("expected HostReady=true, reason=%q", plan.HostReadinessReason)
	}

	if err := drv.Create(ctx, driver.CreateRequest{
		Name: "bliss-test",
		Options: map[string]any{
			"media_path":     iso,
			"data_disk_gb":   1,
			"window_enabled": false,
		},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	vmDir := filepath.Join(dataRoot, "vms", "android", "bliss-test")
	fi, err := os.Stat(filepath.Join(vmDir, dataDiskFilename))
	if err != nil {
		t.Fatalf("expected sparse data.img: %v", err)
	}
	if fi.Size() != 1024*1024*1024 {
		t.Fatalf("data.img size = %d, want 1 GiB", fi.Size())
	}
	if _, err := os.Stat(filepath.Join(vmDir, nvramVarsFilename)); err != nil {
		t.Fatalf("expected per-VM OVMF_VARS.fd copy: %v", err)
	}

	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.VMRef{DriverID: drv.ID(), Name: "bliss-test"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	joined := strings.Join(ml.lastArgs, " ")
	if !strings.Contains(joined, "--port-forward 127.0.0.1:0:5555") {
		t.Fatalf("expected ADB port forward in args: %v", ml.lastArgs)
	}

	info, err := drv.Show(ctx, "bliss-test")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if info.State != "running" || len(info.Endpoints) != 1 || info.Endpoints[0].Kind != driver.EndpointADB || info.Endpoints[0].Serial != "127.0.0.1:15555" {
		t.Fatalf("unexpected running VMInfo: state=%q endpoints=%+v", info.State, info.Endpoints)
	}

	shot, err := drv.ConsoleScreenshot(ctx, "bliss-test", driver.ConsoleScreenshotRequest{Path: filepath.Join(dataRoot, "s.png")})
	if err != nil || shot.Width != 1280 || shot.Height != 768 {
		t.Fatalf("ConsoleScreenshot = (%+v, %v)", shot, err)
	}
	if err := drv.ConsolePointer(ctx, "bliss-test", driver.ConsolePointerRequest{Action: "click", X: 500, Y: 500}); err != nil {
		t.Fatalf("ConsolePointer: %v", err)
	}
	if err := drv.Stop(ctx, "bliss-test", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := drv.Delete(ctx, "bliss-test", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

func TestAndroidDriverRejectsARM64PayloadOnX64(t *testing.T) {
	dataRoot := t.TempDir()
	payload := filepath.Join(dataRoot, "payload.bin")
	if err := os.WriteFile(payload, []byte("CrAU\x00\x00\x00\x00\x00\x00\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	drv := Options{DataRoot: func() string { return dataRoot }}.NewDriver()
	defer drv.Close()

	issues := drv.ValidateCreate(context.Background(), driver.CreateRequest{
		Name:    "coloros-test",
		Options: map[string]any{"media_path": payload},
	})
	foundArchErr := false
	for _, iss := range issues {
		if iss.Code == "unsupported_arch" {
			foundArchErr = true
		}
	}
	if !foundArchErr {
		t.Fatalf("expected unsupported_arch validation issue for payload.bin, got %+v", issues)
	}
}

func TestADBClientZipExtract(t *testing.T) {
	dataRoot := t.TempDir()
	zipPath := filepath.Join(dataRoot, "images", "android-tools", "platform-tools-latest-windows.zip")
	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("platform-tools/adb.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("fake-adb"))
	_ = zw.Close()
	_ = f.Close()

	adb := &ADBClient{DataRoot: dataRoot}
	exe, err := adb.ResolveExecutable()
	if err != nil {
		t.Fatalf("ResolveExecutable: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(exe), filepath.Join("platform-tools", "adb.exe")) {
		t.Fatalf("unexpected extracted adb path %q", exe)
	}
}

func writeFakeISO9660(t *testing.T, path, volID string) {
	t.Helper()
	buf := make([]byte, 34*1024)
	pvd := buf[16*2048:]
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	copy(pvd[40:72], volID)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAndroidDeletePrefersExactConfigName(t *testing.T) {
	data := t.TempDir()
	d := Options{DataRoot: func() string { return data }}.NewDriver()
	defer d.Close()
	// Distinct directory names also exercise this case on Windows.
	for dir, name := range map[string]string{"a-first": "Pixel", "z-last": "pixel"} {
		path := filepath.Join(d.vmsRoot(), dir)
		if err := driver.WriteOwnerDriver(path, d.ID()); err != nil {
			t.Fatal(err)
		}
		if err := driver.WriteVMRecord(path, configFilename, androidConfig{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Delete(t.Context(), "pixel", false, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.vmsRoot(), "z-last")); !os.IsNotExist(err) {
		t.Fatalf("exact match still present: %v", err)
	}
	cfg, dir, err := d.findOwnedVM("PIXEL")
	if err != nil || cfg.Name != "Pixel" || filepath.Base(dir) != "a-first" {
		t.Fatalf("case-insensitive fallback = %q, %q, %v", cfg.Name, dir, err)
	}
}

func TestAndroidDeleteRejectsTraversalAndChangedRoot(t *testing.T) {
	data, other := t.TempDir(), t.TempDir()
	dir := filepath.Join(data, filepath.FromSlash(VMRoot), "pixel")
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteVMRecord(dir, configFilename, androidConfig{Name: "../escape"}); err != nil {
		t.Fatal(err)
	}
	d := Options{DataRoot: func() string { return data }}.NewDriver()
	defer d.Close()
	if err := d.Delete(t.Context(), "../escape", false, nil, nil); err == nil {
		t.Fatal("accepted a traversal name from an on-disk config")
	}
	if err := driver.WriteVMRecord(dir, configFilename, androidConfig{Name: "pixel"}); err != nil {
		t.Fatal(err)
	}
	for _, keep := range []bool{true, false} {
		first := true
		d.opts.DataRoot = func() string {
			if first {
				first = false
				return data
			}
			return other
		}
		if err := d.Delete(t.Context(), "pixel", keep, nil, nil); err == nil || !strings.Contains(err.Error(), "outside") {
			t.Fatalf("Delete after root change (keep=%v) = %v", keep, err)
		}
		if !d.isOwnedDir(dir) {
			t.Fatal("removed ownership outside current VM root")
		}
	}
}

func TestAndroidDeleteRejectsLinkedRoot(t *testing.T) {
	data := t.TempDir()
	d := Options{DataRoot: func() string { return data }}.NewDriver()
	defer d.Close()
	dir := filepath.Join(data, "other", "guest")
	if err := driver.WriteOwnerDriver(dir, d.ID()); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteVMRecord(dir, configFilename, androidConfig{Name: "guest"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Dir(d.vmsRoot()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "other"), d.vmsRoot()); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := d.Delete(t.Context(), "guest", false, nil, nil); err == nil {
		t.Fatal("deleted VM through a redirected Android root")
	}
	if !d.isOwnedDir(dir) {
		t.Fatal("removed directory behind link")
	}
}

func TestAndroidCreatePreservesExistingDirectoryAndRejectsUnbootableMedia(t *testing.T) {
	dataRoot := t.TempDir()
	ovmfDir := filepath.Join(dataRoot, "images", "ovmf-debian")
	if err := os.MkdirAll(ovmfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fwCode := filepath.Join(ovmfDir, "OVMF_CODE_4M.fd")
	if err := os.WriteFile(fwCode, []byte("fw"), 0o644); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dataRoot, "Bliss-v16-x86_64.iso")
	writeFakeISO9660(t, iso, "BLISS_OS_X86_64")

	drv := Options{DataRoot: func() string { return dataRoot }}.NewDriver()
	defer drv.Close()

	// C1: Existing directory with sentinel files + data.img must NOT be deleted on Create error.
	existingDir := filepath.Join(dataRoot, "vms", "android", "existing-vm")
	if err := os.MkdirAll(existingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(existingDir, "sentinel.txt")
	existingDisk := filepath.Join(existingDir, dataDiskFilename)
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(existingDisk, []byte("keep-disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := drv.Create(context.Background(), driver.CreateRequest{
		Name:    "existing-vm",
		Dir:     existingDir,
		Options: map[string]any{"media_path": iso, "data_disk_gb": 1},
	}, io.Discard, io.Discard); err == nil {
		t.Fatalf("expected error creating into existing directory")
	}
	if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "keep-me" {
		t.Fatalf("sentinel file lost or corrupted: (%q, %v)", string(raw), err)
	}
	if raw, err := os.ReadFile(existingDisk); err != nil || string(raw) != "keep-disk" {
		t.Fatalf("existing data.img lost or corrupted: (%q, %v)", string(raw), err)
	}

	// C1: Escaping req.Dir outside vms/android must be rejected.
	outsideDir := filepath.Join(t.TempDir(), "escape")
	if err := drv.Create(context.Background(), driver.CreateRequest{
		Name:    "escape-vm",
		Dir:     outsideDir,
		Options: map[string]any{"media_path": iso, "data_disk_gb": 0},
	}, io.Discard, io.Discard); err == nil {
		t.Fatalf("expected error when req.Dir escapes vms/android")
	}

	// M2: Unbootable unknown/random media file must be rejected.
	garbage := filepath.Join(dataRoot, "garbage.bin")
	if err := os.WriteFile(garbage, []byte("not-an-iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	if issues := drv.ValidateCreate(context.Background(), driver.CreateRequest{
		Name:    "bad-media",
		Options: map[string]any{"media_path": garbage},
	}); len(issues) == 0 {
		t.Fatalf("expected validation error for unbootable unknown media")
	}
}

func TestAndroidConcurrentStartLaunchesOnce(t *testing.T) {
	dataRoot := t.TempDir()
	ovmfDir := filepath.Join(dataRoot, "images", "ovmf-debian")
	if err := os.MkdirAll(ovmfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fwCode := filepath.Join(ovmfDir, "OVMF_CODE_4M.fd")
	if err := os.WriteFile(fwCode, []byte("fw"), 0o644); err != nil {
		t.Fatal(err)
	}
	iso := filepath.Join(dataRoot, "Bliss-v16-x86_64.iso")
	writeFakeISO9660(t, iso, "BLISS_OS_X86_64")

	ml := &mockLauncher{launchDelay: 80 * time.Millisecond}
	drv := Options{DataRoot: func() string { return dataRoot }, Launcher: ml}.NewDriver()
	defer drv.Close()

	ctx := context.Background()
	if err := drv.Create(ctx, driver.CreateRequest{
		Name:    "race-vm",
		Options: map[string]any{"media_path": iso, "data_disk_gb": 0},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := drv.Start(ctx, driver.StartRequest{Ref: driver.VMRef{DriverID: drv.ID(), Name: "race-vm"}})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Start error: %v", err)
		}
	}
	if got := ml.launchCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 VMM launch for concurrent Start, got %d", got)
	}
}

func TestRealBlissOSAndroidDriverEndToEnd(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("REIMS_REAL_ANDROID_E2E") != "1" {
		t.Skip("set REIMS_REAL_ANDROID_E2E=1 on Windows to run real WHP Bliss OS androiddriver E2E")
	}
	vmmExe := strings.TrimSpace(os.Getenv("REIMS_FYRUN_EXE"))
	iso := strings.TrimSpace(os.Getenv("REIMS_ANDROID_ISO"))
	fwCode := strings.TrimSpace(os.Getenv("REIMS_OVMF_CODE"))
	fwVars := strings.TrimSpace(os.Getenv("REIMS_OVMF_VARS"))
	if vmmExe == "" || iso == "" || fwCode == "" || fwVars == "" {
		t.Skip("set REIMS_FYRUN_EXE, REIMS_ANDROID_ISO, REIMS_OVMF_CODE, and REIMS_OVMF_VARS to run real Bliss OS E2E")
	}
	for _, p := range []string{vmmExe, iso, fwCode, fwVars} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("required asset missing: %s", p)
		}
	}

	dataRoot := t.TempDir()
	drv := Options{
		DataRoot:             func() string { return dataRoot },
		VMMPath:              vmmExe,
		ACPIShutdownTimeout:  4 * time.Second,
		ForceShutdownTimeout: 5 * time.Second,
	}.NewDriver()
	defer drv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := drv.Create(ctx, driver.CreateRequest{
		Name: "bliss-e2e",
		Options: map[string]any{
			"media_path":     iso,
			"firmware_code":  fwCode,
			"firmware_vars":  fwVars,
			"cpus":           4,
			"memory_mib":     3072,
			"data_disk_gb":   2,
			"window_enabled": false,
		},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() {
		_ = drv.Delete(context.Background(), "bliss-e2e", false, io.Discard, io.Discard)
		drv.Close()
	})

	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.VMRef{DriverID: drv.ID(), Name: "bliss-e2e"}}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	info, err := drv.Show(ctx, "bliss-e2e")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if len(info.Endpoints) == 0 || info.Endpoints[0].Kind != driver.EndpointADB {
		t.Fatalf("expected EndpointADB, got %+v", info.Endpoints)
	}
	t.Logf("Android VM running with ADB endpoint %s", info.Endpoints[0].Serial)

	// Wait for Bliss OS Android 13 Home app selector, then click Launcher3 -> Always via ConsoleDriver!
	time.Sleep(68 * time.Second)
	if err := drv.ConsolePointer(ctx, "bliss-e2e", driver.ConsolePointerRequest{
		Action: "click", X: 500, Y: 590, Width: 1280, Height: 768, Button: "left",
	}); err != nil {
		t.Fatalf("ConsolePointer click Launcher3: %v", err)
	}
	time.Sleep(1 * time.Second)
	if err := drv.ConsolePointer(ctx, "bliss-e2e", driver.ConsolePointerRequest{
		Action: "click", X: 832, Y: 705, Width: 1280, Height: 768, Button: "left",
	}); err != nil {
		t.Fatalf("ConsolePointer click Always: %v", err)
	}
	time.Sleep(8 * time.Second)

	shotPath := strings.TrimSpace(os.Getenv("REIMS_ANDROID_E2E_SCREENSHOT"))
	if shotPath == "" {
		shotPath = filepath.Join(t.TempDir(), "blissos-androiddriver-home.png")
	}
	shot, err := drv.ConsoleScreenshot(ctx, "bliss-e2e", driver.ConsoleScreenshotRequest{Path: shotPath})
	if err != nil {
		t.Fatalf("ConsoleScreenshot: %v", err)
	}
	t.Logf("Captured Android desktop screenshot %s (%dx%d)", shot.Path, shot.Width, shot.Height)

	if err := drv.Stop(ctx, "bliss-e2e", true, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
