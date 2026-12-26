package wsldriver

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/drivertest"
)

func encodeUTF16LE(s string, withBOM bool) []byte {
	u16 := utf16.Encode([]rune(s))
	var buf bytes.Buffer
	if withBOM {
		buf.Write([]byte{0xFF, 0xFE})
	}
	for _, v := range u16 {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], v)
		buf.Write(b[:])
	}
	return buf.Bytes()
}

type fakeWSLState struct {
	mu           sync.Mutex
	distros      map[string]*DistroEntry // lowercase key
	lxss         map[string]LxssEntry
	calls        [][]string
	keepaliveCnt int
	stoppedCnt   int
	nextGUID     int
}

func newFakeWSL(initial ...DistroEntry) *fakeWSLState {
	m := make(map[string]*DistroEntry, len(initial))
	lx := make(map[string]LxssEntry, len(initial))
	for i, d := range initial {
		cp := d
		key := strings.ToLower(d.Name)
		m[key] = &cp
		lx[key] = LxssEntry{
			GUID:     fmt.Sprintf("{host-guid-%d}", i+1),
			Name:     d.Name,
			BasePath: filepath.Join(`C:\Users\Host\AppData\Local\Packages`, d.Name),
			Version:  d.Version,
		}
	}
	return &fakeWSLState{distros: m, lxss: lx}
}

func (f *fakeWSLState) Inspect(_ context.Context) (map[string]LxssEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]LxssEntry, len(f.lxss))
	for k, v := range f.lxss {
		out[k] = v
	}
	return out, nil
}

func (f *fakeWSLState) Run(_ context.Context, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cpArgs := append([]string(nil), args...)
	f.calls = append(f.calls, cpArgs)

	if len(args) >= 2 && args[0] == "--list" && args[1] == "--verbose" {
		if len(f.distros) == 0 {
			return encodeUTF16LE("Windows Subsystem for Linux has no installed distributions.\r\n", false), nil, errors.New("exit status 1")
		}
		var sb strings.Builder
		sb.WriteString("  NAME                   STATE           VERSION\r\n")
		for _, d := range f.distros {
			mark := " "
			if d.Default {
				mark = "*"
			}
			state := "Stopped"
			if d.State == "running" {
				state = "Running"
			}
			fmt.Fprintf(&sb, "%s %-22s %-15s %d\r\n", mark, d.Name, state, d.Version)
		}
		return encodeUTF16LE(sb.String(), false), nil, nil
	}

	if len(args) >= 4 && args[0] == "--import" {
		name := args[1]
		installDir := args[2]
		ver := 2
		for i := 4; i+1 < len(args); i++ {
			if args[i] == "--version" && args[i+1] == "1" {
				ver = 1
			}
		}
		key := strings.ToLower(name)
		if _, exists := f.distros[key]; exists {
			return nil, encodeUTF16LE("already exists", true), errors.New("exit status 1")
		}
		f.nextGUID++
		f.distros[key] = &DistroEntry{Name: name, State: "stopped", Version: ver}
		f.lxss[key] = LxssEntry{
			GUID:     fmt.Sprintf("{reims-guid-%d}", f.nextGUID),
			Name:     name,
			BasePath: normalizeLxssPath(installDir),
			Version:  ver,
		}
		return encodeUTF16LE("The operation completed successfully.\r\n", true), nil, nil
	}

	if len(args) >= 3 && args[0] == "--export" {
		key := strings.ToLower(args[1])
		if _, ok := f.distros[key]; !ok {
			return nil, encodeUTF16LE("distro not found", true), errors.New("exit status 1")
		}
		outFile := args[2]
		if err := os.WriteFile(outFile, []byte("fake-wsl-vhd-snapshot-"+key), 0o644); err != nil {
			return nil, encodeUTF16LE(err.Error(), true), err
		}
		return encodeUTF16LE("The operation completed successfully.\r\n", true), nil, nil
	}

	if len(args) >= 2 && args[0] == "-d" {
		key := strings.ToLower(args[1])
		if _, ok := f.distros[key]; !ok {
			return nil, encodeUTF16LE("distro not found", true), errors.New("exit status 1")
		}
		return nil, nil, nil
	}

	if len(args) >= 2 && args[0] == "--terminate" {
		key := strings.ToLower(args[1])
		d, ok := f.distros[key]
		if !ok {
			return nil, encodeUTF16LE("distro not found", true), errors.New("exit status 1")
		}
		d.State = "stopped"
		return nil, nil, nil
	}

	if len(args) >= 2 && args[0] == "--unregister" {
		key := strings.ToLower(args[1])
		if _, ok := f.distros[key]; !ok {
			return nil, encodeUTF16LE("distro not found", true), errors.New("exit status 1")
		}
		delete(f.distros, key)
		delete(f.lxss, key)
		return nil, nil, nil
	}

	return nil, nil, fmt.Errorf("unexpected wsl args: %v", args)
}

func (f *fakeWSLState) StartKeepalive(_ context.Context, distro string) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.ToLower(distro)
	d, ok := f.distros[key]
	if !ok {
		return nil, errors.New("distro not found")
	}
	d.State = "running"
	f.keepaliveCnt++
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.stoppedCnt++
			f.mu.Unlock()
		})
	}, nil
}

func (f *fakeWSLState) hasCallPrefix(prefix ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if len(call) < len(prefix) {
			continue
		}
		match := true
		for i := range prefix {
			if call[i] != prefix[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestDecodeWSLOutputAndParseListVerbose(t *testing.T) {
	rawText := "  NAME                   STATE           VERSION\r\n" +
		"* Ubuntu                 Stopped         2\r\n" +
		"  debian-13              Running         2\r\n" +
		"  Alpine_3.25            Stopped         1\r\n"

	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"utf16le_no_bom", encodeUTF16LE(rawText, false)},
		{"utf16le_with_bom", encodeUTF16LE(rawText, true)},
		{"utf8_with_bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte(rawText)...)},
		{"utf8_plain", []byte(rawText)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded := decodeWSLOutput(tc.raw)
			if strings.ContainsRune(decoded, '\x00') {
				t.Fatalf("decoded text still contains NUL bytes: %q", decoded)
			}
			entries := parseListVerbose(decoded)
			if len(entries) != 3 {
				t.Fatalf("got %d entries (%+v), want 3", len(entries), entries)
			}
			if entries[0].Name != "Ubuntu" || entries[0].State != "stopped" || entries[0].Version != 2 || !entries[0].Default {
				t.Errorf("entry[0] = %+v", entries[0])
			}
			if entries[1].Name != "debian-13" || entries[1].State != "running" || entries[1].Version != 2 || entries[1].Default {
				t.Errorf("entry[1] = %+v", entries[1])
			}
			if entries[2].Name != "Alpine_3.25" || entries[2].State != "stopped" || entries[2].Version != 1 || entries[2].Default {
				t.Errorf("entry[2] = %+v", entries[2])
			}
		})
	}
}

func TestStrictDeleteGuardProtectsHostDefaultSystemAndSpoofedDistros(t *testing.T) {
	dataRoot := t.TempDir()
	fake := newFakeWSL(
		DistroEntry{Name: "Ubuntu", State: "stopped", Version: 2, Default: true},
		DistroEntry{Name: "docker-desktop", State: "running", Version: 2},
		DistroEntry{Name: "rancher-desktop-data", State: "stopped", Version: 2},
		DistroEntry{Name: "host-debian", State: "stopped", Version: 2},
	)
	drv := Options{
		DataRoot:  func() string { return dataRoot },
		Commander: fake,
		Lxss:      fake,
		HostArch:  "amd64",
	}.NewDriver()
	defer drv.Close()
	ctx := context.Background()

	// Even if someone plants a spoofed owner marker under <dataRoot>/vms/wsl/host-debian,
	// Lxss BasePath points outside <dataRoot>/vms/wsl, so Delete MUST still refuse!
	spoofDir := filepath.Join(dataRoot, "vms", "wsl", "host-debian")
	if err := driver.WriteOwnerDriver(spoofDir, drv.ID()); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteVMRecord(spoofDir, recordFilename, vmRecord{
		Name:       "host-debian",
		DriverID:   drv.ID(),
		InstallDir: spoofDir,
	}); err != nil {
		t.Fatal(err)
	}

	// Same spoof check for docker-desktop and default Ubuntu.
	for _, protected := range []string{"Ubuntu", "ubuntu", "docker-desktop", "rancher-desktop-data", "host-debian"} {
		err := drv.Delete(ctx, protected, false, io.Discard, io.Discard)
		if !errors.Is(err, ErrUnmanagedDistro) {
			t.Fatalf("Delete(%q) err = %v, want ErrUnmanagedDistro", protected, err)
		}
	}
	if fake.hasCallPrefix("--unregister") {
		t.Fatalf("wsl --unregister was called on protected distro! calls=%v", fake.calls)
	}
	if fake.hasCallPrefix("--shutdown") {
		t.Fatalf("wsl --shutdown must NEVER be called! calls=%v", fake.calls)
	}

	// List must mark host-debian as unmanaged too because Lxss BasePath does not match.
	vm, err := drv.Show(ctx, "host-debian")
	if err != nil {
		t.Fatalf("Show(host-debian): %v", err)
	}
	if vm.DriverData["managed"] != false {
		t.Fatalf("host-debian with mismatched Lxss BasePath must not be marked managed: %+v", vm.DriverData)
	}

	// Host default Ubuntu CAN be started and stopped (non-destructive), while
	// system runtime distros like docker-desktop remain refused even for Start/Stop.
	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv.ID(), "Ubuntu")}); err != nil {
		t.Fatalf("Start(Ubuntu) unexpected error: %v", err)
	}
	if err := drv.Stop(ctx, "Ubuntu", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop(Ubuntu) unexpected error: %v", err)
	}
	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv.ID(), "docker-desktop")}); !errors.Is(err, ErrUnmanagedDistro) {
		t.Fatalf("Start(docker-desktop) err = %v, want ErrUnmanagedDistro", err)
	}
}

func TestManagedCreateKeepaliveStopAndDelete(t *testing.T) {
	dataRoot := t.TempDir()
	rootfs := filepath.Join(t.TempDir(), "debian-13.tar.xz")
	if err := os.WriteFile(rootfs, []byte("fake-rootfs"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := newFakeWSL(DistroEntry{Name: "Ubuntu", State: "stopped", Version: 2, Default: true})
	drv := Options{
		DataRoot:  func() string { return dataRoot },
		Commander: fake,
		Lxss:      fake,
		HostArch:  "amd64",
	}.NewDriver()
	defer drv.Close()
	ctx := context.Background()

	req := driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "reims-debian",
		Options: map[string]any{
			"rootfs_path":  rootfs,
			"distro":       "debian",
			"wsl_version":  2,
			"default_user": "dev",
		},
	}
	if err := drv.Create(ctx, req, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	vmDir := filepath.Join(dataRoot, "vms", "wsl", "reims-debian")
	if got := driver.ReadOwnerDriver(vmDir); got != drv.ID() {
		t.Fatalf("owner marker = %q, want %q", got, drv.ID())
	}
	if _, err := os.Stat(filepath.Join(vmDir, "vm.toml")); !os.IsNotExist(err) {
		t.Fatal("WSL driver must never create vm.toml")
	}

	inv, err := drv.Inventory(dataRoot)
	if err != nil || len(inv) != 1 || inv[0].Name != "reims-debian" {
		t.Fatalf("Inventory = %+v, err=%v", inv, err)
	}

	vm, err := drv.Show(ctx, "reims-debian")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if vm.DriverData["managed"] != true || vm.DriverData["ownership"] != "reims-go" || vm.GuestOS.Distro != "debian" {
		t.Fatalf("unexpected managed VMInfo: %+v", vm)
	}

	// Start holds a keepalive process.
	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv.ID(), "reims-debian")}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if fake.keepaliveCnt != 1 {
		t.Fatalf("keepaliveCnt = %d, want 1", fake.keepaliveCnt)
	}
	vm, err = drv.Show(ctx, "reims-debian")
	if err != nil || vm.State != "running" || len(vm.Endpoints) != 1 || !vm.Endpoints[0].Ready {
		t.Fatalf("running VMInfo = %+v, err=%v", vm, err)
	}

	// Stop releases keepalive and uses --terminate (never --shutdown).
	if err := drv.Stop(ctx, "reims-debian", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if fake.stoppedCnt != 1 {
		t.Fatalf("stoppedCnt = %d, want 1", fake.stoppedCnt)
	}
	if !fake.hasCallPrefix("--terminate", "reims-debian") {
		t.Fatalf("expected wsl --terminate reims-debian, calls=%v", fake.calls)
	}
	if fake.hasCallPrefix("--shutdown") {
		t.Fatalf("wsl --shutdown must never be called, calls=%v", fake.calls)
	}

	if err := drv.Set(ctx, driver.SetRequest{Name: "reims-debian", Changes: map[string]any{"default_user": "alice"}}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Set: %v", err)
	}

	if err := drv.Delete(ctx, "reims-debian", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Delete managed distro: %v", err)
	}
	if _, err := os.Stat(vmDir); !os.IsNotExist(err) {
		t.Fatalf("managed dir %s still exists after Delete", vmDir)
	}
	if _, err := drv.Show(ctx, "Ubuntu"); err != nil {
		t.Fatalf("unmanaged Ubuntu was affected by managed delete: %v", err)
	}
}

func TestCreatePlanReadOnlyAndCapabilityGated(t *testing.T) {
	dataRoot := filepath.Join(t.TempDir(), "nonexistent-root")
	fake := newFakeWSL()
	drv := Options{
		DataRoot:  func() string { return dataRoot },
		Commander: fake,
		Lxss:      fake,
	}.NewDriver()

	if _, ok := driver.CreatePlanProviderOf(drv); !ok {
		t.Fatal("WSL driver must satisfy capability-gated CreatePlanProviderOf")
	}

	spec, err := drv.CreatePlan(context.Background(), driver.CreatePlanInput{
		DriverID: drv.ID(),
		Distro:   "debian",
		Host: host.Report{
			LogicalCPUs: 12,
			TotalRAMGB:  16,
			WSL:         &host.WSLStatus{State: host.Ready, Ready: true, ExePath: `C:\Windows\System32\wsl.exe`},
		},
		ExistingNames: []string{"wsl-debian"},
	})
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	if !spec.HostReady || spec.RecommendedName != "wsl-debian-2" || spec.SourceMode != "wsl-rootfs" || spec.CPUs != 4 || spec.Memory != "4G" {
		t.Fatalf("unexpected CreatePlanSpec: %+v", spec)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("CreatePlan must not invoke wsl.exe, got calls=%v", fake.calls)
	}
	if _, err := os.Stat(dataRoot); !os.IsNotExist(err) {
		t.Fatalf("CreatePlan must be read-only and not create %s", dataRoot)
	}

	// Host with missing WSL reports HostReady=false cleanly.
	unready, err := drv.CreatePlan(context.Background(), driver.CreatePlanInput{
		Host: host.Report{WSL: &host.WSLStatus{State: host.NotReady, Ready: false, Detail: "wsl.exe missing"}},
	})
	if err != nil || unready.HostReady || unready.HostReadinessReason == "" {
		t.Fatalf("unready CreatePlan = %+v, err=%v", unready, err)
	}
}

type wslSuiteAdapter struct{ d *Driver }

func convertSuite[T any](in any) (T, error) {
	var out T
	raw, err := json.Marshal(in)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}

func (a wslSuiteAdapter) ID() string             { return a.d.ID() }
func (a wslSuiteAdapter) Capabilities() []string { return a.d.Capabilities() }
func (a wslSuiteAdapter) List(ctx context.Context) ([]drivertest.VMInfo, error) {
	vms, err := a.d.List(ctx)
	if err != nil {
		return nil, err
	}
	return convertSuite[[]drivertest.VMInfo](vms)
}
func (a wslSuiteAdapter) Show(ctx context.Context, name string) (drivertest.VMInfo, error) {
	vm, err := a.d.Show(ctx, name)
	if err != nil {
		return drivertest.VMInfo{}, err
	}
	return convertSuite[drivertest.VMInfo](vm)
}
func (a wslSuiteAdapter) ValidateCreate(ctx context.Context, req drivertest.CreateRequest) []drivertest.ValidationIssue {
	issues := a.d.ValidateCreate(ctx, driver.CreateRequest{DriverID: req.DriverID, Name: req.Name, Dir: req.Dir, Options: req.Options})
	out, _ := convertSuite[[]drivertest.ValidationIssue](issues)
	return out
}
func (a wslSuiteAdapter) Create(ctx context.Context, req drivertest.CreateRequest) error {
	return a.d.Create(ctx, driver.CreateRequest{DriverID: req.DriverID, Name: req.Name, Dir: req.Dir, Options: req.Options}, io.Discard, io.Discard)
}
func (a wslSuiteAdapter) Start(ctx context.Context, name string) error {
	_, err := a.d.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(a.d.ID(), name), Stdout: io.Discard, Stderr: io.Discard})
	return err
}
func (a wslSuiteAdapter) Stop(ctx context.Context, name string, force bool) error {
	return a.d.Stop(ctx, name, force, io.Discard, io.Discard)
}
func (a wslSuiteAdapter) Delete(ctx context.Context, name string, keepFiles bool) error {
	return a.d.Delete(ctx, name, keepFiles, io.Discard, io.Discard)
}
func (a wslSuiteAdapter) ListSnapshots(ctx context.Context, name string) ([]drivertest.DiskSnapshot, error) {
	snaps, err := a.d.ListSnapshots(ctx, name)
	if err != nil {
		return nil, err
	}
	return convertSuite[[]drivertest.DiskSnapshot](snaps)
}
func (a wslSuiteAdapter) RunSnapshot(ctx context.Context, name, operation, snapName string) error {
	return a.d.RunSnapshot(ctx, name, operation, snapName, io.Discard, io.Discard)
}
func (a wslSuiteAdapter) CloneCoW(ctx context.Context, source, clone string) error {
	_, err := a.d.CloneCoWWithInfo(ctx, source, clone, io.Discard, io.Discard)
	return err
}

func TestWSLDriverPassesContractSuite(t *testing.T) {
	dataRoot := t.TempDir()
	rootfs := filepath.Join(t.TempDir(), "alpine-minirootfs.tar.gz")
	if err := os.WriteFile(rootfs, []byte("mock-alpine-rootfs"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := newFakeWSL()
	drv := Options{
		DataRoot:  func() string { return dataRoot },
		Commander: fake,
		Lxss:      fake,
		HostArch:  "amd64",
	}.NewDriver()
	defer drv.Close()
	drivertest.Run(t, drivertest.Config{
		Driver:        wslSuiteAdapter{drv},
		VMName:        "drivertest-wsl",
		CreateOptions: map[string]any{"rootfs_path": rootfs, "distro": "alpine"},
		Settle:        5 * time.Second,
	})
}

// TestRealHostWSLReadOnlyDiscovery performs a strictly READ-ONLY check against
// the local Windows host's wsl.exe (`--list --verbose` only) and read-only
// HKCU Lxss registry metadata. It never starts, stops, creates, or unregisters
// any WSL distribution.
func TestRealHostWSLReadOnlyDiscovery(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("REIMS_REAL_WSL_E2E") != "1" {
		t.Skip("set REIMS_REAL_WSL_E2E=1 on Windows to run real host WSL read-only discovery")
	}
	st := host.ProbeWSL()
	if st == nil || !st.Ready {
		t.Skip("wsl.exe not ready on this host")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drv := Options{
		DataRoot: func() string { return t.TempDir() },
		WSLPath:  st.ExePath,
	}.NewDriver()
	vms, err := drv.List(ctx)
	if err != nil {
		t.Fatalf("real WSL List failed: %v", err)
	}
	t.Logf("read-only real WSL discovery found %d distro(s)", len(vms))
	for _, vm := range vms {
		t.Logf("  distro=%q state=%q wsl_version=%v default=%v managed=%v lxss_guid=%v endpoints=%+v",
			vm.Name, vm.State, vm.DriverData["wsl_version"], vm.DriverData["wsl_default"], vm.DriverData["managed"], vm.DriverData["lxss_guid"], vm.Endpoints)
		if vm.DriverID != drv.ID() {
			t.Errorf("distro %q has DriverID %q, want %q", vm.Name, vm.DriverID, drv.ID())
		}
		if vm.DriverData["managed"] != false {
			t.Errorf("pre-existing host distro %q should be marked unmanaged", vm.Name)
		}
		if vm.GuestOS == nil || vm.GuestOS.Family != driver.GuestFamilyLinux {
			t.Errorf("distro %q has unexpected GuestOS: %+v", vm.Name, vm.GuestOS)
		}
	}
}

func TestWSLOwnershipFailClosedAndKeepFilesRejected(t *testing.T) {
	dataRoot := t.TempDir()
	rootfs := filepath.Join(t.TempDir(), "alpine.tar.gz")
	if err := os.WriteFile(rootfs, []byte("mock-rootfs"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := newFakeWSL(
		DistroEntry{Name: "Ubuntu", State: "stopped", Version: 2, Default: true},
		DistroEntry{Name: "docker-desktop", State: "running", Version: 2},
		DistroEntry{Name: "UserFedora", State: "running", Version: 2},
	)
	drv := Options{
		DriverIDFunc: func() string { return "reims.driver.wsl" },
		DataRoot:     func() string { return dataRoot },
		Commander:    fake,
		Lxss:         fake,
		HostArch:     "amd64",
	}.NewDriver()
	defer drv.Close()

	if drv.ID() != "reims.driver.wsl" {
		t.Fatalf("DriverIDFunc = %q, want reims.driver.wsl", drv.ID())
	}

	// Protected system container runtimes must still be refused for Start and Stop,
	// while destructive Delete must still refuse ALL unmanaged host distros.
	if _, err := drv.Start(context.Background(), driver.StartRequest{Ref: driver.NewVMRef(drv.ID(), "docker-desktop")}); !errors.Is(err, ErrUnmanagedDistro) {
		t.Fatalf("Start(docker-desktop) = %v, want ErrUnmanagedDistro", err)
	}
	if err := drv.Stop(context.Background(), "docker-desktop", true, io.Discard, io.Discard); !errors.Is(err, ErrUnmanagedDistro) {
		t.Fatalf("Stop(docker-desktop) = %v, want ErrUnmanagedDistro", err)
	}
	for _, target := range []string{"Ubuntu", "docker-desktop", "UserFedora"} {
		if err := drv.Delete(context.Background(), target, false, io.Discard, io.Discard); !errors.Is(err, ErrUnmanagedDistro) {
			t.Fatalf("Delete(%q) = %v, want ErrUnmanagedDistro", target, err)
		}
	}

	// Create a managed distro.
	if err := drv.Create(context.Background(), driver.CreateRequest{
		Name:    "managed-alpine",
		Options: map[string]any{"rootfs_path": rootfs, "distro": "alpine"},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}

	// C2: Delete with keepFiles=true must fail without unregistering.
	if err := drv.Delete(context.Background(), "managed-alpine", true, io.Discard, io.Discard); err == nil {
		t.Fatalf("expected error on Delete(keepFiles=true)")
	}
	if fake.hasCallPrefix("--unregister", "managed-alpine") {
		t.Fatalf("Delete(keepFiles=true) must never call --unregister")
	}

	// C3: Missing Lxss GUID or registry entry must fail closed.
	fake.mu.Lock()
	delete(fake.lxss, "managed-alpine")
	fake.mu.Unlock()
	if err := drv.Delete(context.Background(), "managed-alpine", false, io.Discard, io.Discard); !errors.Is(err, ErrUnmanagedDistro) {
		t.Fatalf("Delete without Lxss metadata = %v, want ErrUnmanagedDistro", err)
	}

	// C3: Directory name mismatching record.Name must not allow unregistering another distro.
	spoofDir := filepath.Join(dataRoot, filepath.FromSlash(VMRoot), "UserFedora")
	if err := os.MkdirAll(spoofDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteOwnerDriver(spoofDir, drv.ID()); err != nil {
		t.Fatal(err)
	}
	if err := driver.WriteVMRecord(spoofDir, recordFilename, vmRecord{
		Name:       "other-distro",
		DriverID:   drv.ID(),
		InstallDir: spoofDir,
	}); err != nil {
		t.Fatal(err)
	}
	if err := drv.Delete(context.Background(), "UserFedora", false, io.Discard, io.Discard); !errors.Is(err, ErrUnmanagedDistro) {
		t.Fatalf("Delete with spoofed dir name = %v, want ErrUnmanagedDistro", err)
	}

	// Clean host first-imported managed distro marked default (*) by WSL must still be manageable.
	cleanRoot := t.TempDir()
	cleanFake := newFakeWSL()
	cleanDrv := Options{
		DriverIDFunc: func() string { return "reims.driver.wsl" },
		DataRoot:     func() string { return cleanRoot },
		Commander:    cleanFake,
		Lxss:         cleanFake,
		HostArch:     "amd64",
	}.NewDriver()
	defer cleanDrv.Close()
	if err := cleanDrv.Create(context.Background(), driver.CreateRequest{
		Name:    "first-alpine",
		Options: map[string]any{"rootfs_path": rootfs, "distro": "alpine"},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create(first-alpine): %v", err)
	}
	cleanFake.mu.Lock()
	cleanFake.distros["first-alpine"].Default = true
	cleanFake.mu.Unlock()
	if _, err := cleanDrv.Start(context.Background(), driver.StartRequest{Ref: driver.NewVMRef(cleanDrv.ID(), "first-alpine")}); err != nil {
		t.Fatalf("Start managed default distro: %v", err)
	}
	if err := cleanDrv.Stop(context.Background(), "first-alpine", true, io.Discard, io.Discard); err != nil {
		t.Fatalf("Stop managed default distro: %v", err)
	}
	if err := cleanDrv.Delete(context.Background(), "first-alpine", false, io.Discard, io.Discard); err != nil {
		t.Fatalf("Delete managed default distro: %v", err)
	}

	// CreatePlan must accept canonical "wsl-rootfs" and echo it consistently.
	plan, err := cleanDrv.CreatePlan(context.Background(), driver.CreatePlanInput{SourceMode: "wsl-rootfs", Distro: "alpine"})
	if err != nil || plan.SourceMode != "wsl-rootfs" {
		t.Fatalf("CreatePlan(wsl-rootfs) = (%+v, %v)", plan, err)
	}
}
