package app

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/goldengate"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/macosdriver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestIsGoldenGateDonorKind(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want bool
	}{
		{"", true},
		{"q35", true},
		{"q35-x86_64", true},
		{"x86_64", true},
		{"x86-64 macOS guest (q35 and OpenCore, WHPX)", true},
		{"arm64", false},
		{"aarch64", false},
		{"vmapple", false},
		{"ARM64 macOS guest (vmapple)", false},
		{"unknown", false},
	} {
		if got := isGoldenGateDonorKind(tc.kind); got != tc.want {
			t.Errorf("isGoldenGateDonorKind(%q) = %t, want %t", tc.kind, got, tc.want)
		}
	}
}

func TestMain(m *testing.M) {
	bin := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	switch bin {
	case "reims-ctl", "reims-util", "qemu-img", "qemu-system-x86_64":
		if err := goldenGateTestProcess(bin, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func goldenGateTestProcess(bin string, args []string) error {
	if bin == "qemu-system-x86_64" {
		if slices.Equal(args, []string{"-device", "help"}) {
			if os.Getenv("REIMS_GG_TEST_FAIL") != "graphics" {
				fmt.Println(`name "reims-graphics-pci", bus PCI`)
			}
			return nil
		}
		listener, err := net.Listen("unix", args[0])
		if err != nil {
			return err
		}
		defer listener.Close()
		if err := os.WriteFile("qmp-ready", nil, 0o600); err != nil {
			return err
		}
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := fmt.Fprintln(conn, `{"QMP":{}}`); err != nil {
			return err
		}
		decoder := json.NewDecoder(conn)
		for _, want := range []string{"qmp_capabilities", "quit"} {
			var request struct{ Execute string }
			if err := decoder.Decode(&request); err != nil {
				return err
			}
			if request.Execute != want {
				return fmt.Errorf("QMP request = %q, want %q", request.Execute, want)
			}
			if _, err := fmt.Fprintln(conn, `{"return":{}}`); err != nil {
				return err
			}
		}
		return os.WriteFile("qmp-quit", nil, 0o600)
	}
	if bin == "reims-util" {
		dir := filepath.Dir(args[len(args)-1])
		for _, name := range []string{"OVMF_CODE.fd", "OVMF_VARS.fd"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
	if bin == "qemu-img" {
		switch args[0] {
		case "info":
			fmt.Println(`{"format":"qcow2","format-specific":{"data":{"compat":"1.1"}}}`)
			return nil
		case "convert", "create":
			dest := args[len(args)-1]
			if args[0] == "create" && len(args) == 5 {
				dest = args[len(args)-2]
				if filepath.Base(dest) == "target.qcow2" && args[len(args)-1] != "80G" {
					return fmt.Errorf("target disk size = %q, want 80G", args[len(args)-1])
				}
			}
			return os.WriteFile(dest, []byte("fixture disk"), 0o644)
		}
	}
	root := filepath.Join(os.Getenv("XDG_DATA_HOME"), "reims-ctl", "vms")
	value := func(flag string) string {
		index := slices.Index(args, flag)
		if index < 0 || index+1 == len(args) {
			return ""
		}
		return args[index+1]
	}
	switch args[0] {
	case "list":
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		vms := []reims.VMListItem{}
		for _, entry := range entries {
			dir := filepath.Join(root, entry.Name())
			if _, err := os.Stat(filepath.Join(dir, "vm.toml")); err == nil {
				state := "stopped"
				if entry.Name() == "running" {
					state = "running"
				}
				vms = append(vms, reims.VMListItem{Name: entry.Name(), Dir: dir, State: state})
			}
		}
		return json.NewEncoder(os.Stdout).Encode(vms)
	case "show":
		dir := filepath.Join(root, args[1])
		disk, err := os.ReadFile(filepath.Join(dir, "vm.toml"))
		if err != nil {
			return err
		}
		fmt.Printf("%s\n  state      stopped\n  directory  %s\n  disk       %s (qcow2, ahci)\n  cpus       2\n  memory     4G\n  graphics   Reims vGPU\n", args[1], dir, disk)
		switch args[1] {
		case "tahoe":
			fmt.Println("  kind       q35")
		case "arm":
			fmt.Println("  kind       aarch64")
		case "i440fx":
			fmt.Println("  kind       i440fx")
		}
		if args[1] == "offline" {
			fmt.Println("  network    off")
		} else {
			fmt.Println("  network    on")
		}
		if args[1] == "installer" {
			fmt.Println("  installer  recovery.img")
		}
		return nil
	case "create":
		if args[1] == "--help" {
			fmt.Println("  --opencore <OPENCORE>")
			return nil
		}
		dir := value("--dir")
		if dir == "" {
			dir = filepath.Join(root, args[1])
		}
		if os.Getenv("REIMS_GG_TEST_FAIL") == "create" {
			return errors.New("fixture create failure")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		disk := value("--disk")
		if value("--disk-mode") == "copy" {
			b, err := os.ReadFile(disk)
			if err != nil {
				return err
			}
			disk = filepath.Join(dir, "disk.qcow2")
			if err := os.WriteFile(disk, b, 0o644); err != nil {
				return err
			}
		}
		source := value("--opencore")
		for _, name := range []string{"opencore.qcow2", "OVMF_CODE.fd", "OVMF_VARS.fd"} {
			path := filepath.Join(filepath.Dir(source), name)
			if name == "opencore.qcow2" {
				path = source
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
				return err
			}
		}
		if os.Getenv("REIMS_GG_TEST_FAIL") == "custom-opencore-meta" {
			if err := os.Mkdir(filepath.Join(dir, reims.CustomOpenCoreMetaFileName), 0o755); err != nil {
				return err
			}
		}
		return os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(disk), 0o644)
	case "set":
		if args[1] == "donor" {
			if err := os.WriteFile(filepath.Join(root, "donor-set"), []byte("donor set"), 0o644); err != nil {
				return err
			}
			if value("--cpus") == "" {
				return errors.New("unexpected donor write")
			}
		}
		if os.Getenv("REIMS_GG_TEST_FAIL") == "set" {
			return errors.New("fixture set failure")
		}
		return nil
	case "delete":
		return os.RemoveAll(filepath.Join(root, args[len(args)-1]))
	case "command":
		dir := filepath.Join(root, args[1])
		fmt.Printf("unset VK_DRIVER_FILES\nexec 'qemu-system-x86_64' -drive 'file=%s,if=pflash,format=raw' -drive 'id=disk,if=none,file=%s' -drive 'id=opencore,if=none,file=%s' -netdev 'user,id=net0'\n",
			filepath.Join(dir, "OVMF_VARS.fd"), filepath.Join(dir, "disk.qcow2"), filepath.Join(dir, "opencore.qcow2"))
		return nil
	}
	return fmt.Errorf("unexpected test process %s %v", bin, args)
}

func goldenGateTestWrite(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func goldenGateTestApp(t *testing.T) (*App, string) {
	t.Helper()
	cfg := &config.Config{DataRoot: t.TempDir(), ActiveRuntime: "3731afd-p4", Locale: "en-US"}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	active := rt.Installed{Dir: filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime)}
	goldenGateTestWrite(t, filepath.Join(active.Dir, "manifest.json"), `{"commit":"3731afd-p4","channel":"stable"}`)
	compiler := "reims-vgpu-compile" + filepath.Ext(active.QemuPath())
	goldenGateTestWrite(t, filepath.Join(filepath.Dir(active.QemuPath()), compiler), "fixture compiler")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{active.ReimsCtlPath(), active.ReimsUtilPath(), active.QemuImgPath(), active.QemuPath()} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	donor := goldenGateTargetDir(cfg, "donor", "")
	for _, name := range []string{"disk.qcow2", "opencore.qcow2", "OVMF_CODE.fd", "OVMF_VARS.fd"} {
		goldenGateTestWrite(t, filepath.Join(donor, name), name)
	}
	goldenGateTestWrite(t, filepath.Join(donor, "vm.toml"), filepath.Join(donor, "disk.qcow2"))
	return &App{cfg: cfg}, donor
}

func TestCreateVMRecordsCustomOpenCore(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	opts := reims.CreateOpts{
		Name: "custom", CPUs: 1, SourceMode: "disk",
		Disk: filepath.Join(donor, "disk.qcow2"), DiskMode: "copy", OpenCore: filepath.Join(donor, "opencore.qcow2"),
	}
	if err := a.CreateVM(opts); err != nil {
		t.Fatal(err)
	}
	meta, err := reims.ReadCustomOpenCoreMeta(goldenGateTargetDir(a.cfg, opts.Name, ""))
	if err != nil || !meta.LockedOpenCore || meta.Kind != "custom-opencore" {
		t.Fatalf("ordinary create metadata = %+v, %v", meta, err)
	}
	if err := config.Save(filepath.Join(a.cfg.DataRoot, "reims-go.json"), a.cfg); err != nil {
		t.Fatal(err)
	}
	if code := cli.Main([]string{"--data-root", a.cfg.DataRoot, "vm", "create", "--disk", opts.Disk,
		"--disk-mode", "copy", "--opencore", opts.OpenCore, "--guest-lang=", "custom-cli"}); code != 0 {
		t.Fatalf("CLI create exited %d", code)
	}
	meta, err = reims.ReadCustomOpenCoreMeta(goldenGateTargetDir(a.cfg, "custom-cli", ""))
	if err != nil || !meta.LockedOpenCore || meta.Kind != "custom-opencore" {
		t.Fatalf("CLI create metadata = %+v, %v", meta, err)
	}
	adapter := macosdriver.NewReimsMacOSDriver(func() config.Config { return *a.cfg })
	request := driver.CreateRequest{Name: "custom-driver", Options: map[string]any{
		"disk": opts.Disk, "disk_mode": "copy", "opencore": opts.OpenCore,
	}}
	if err := adapter.Create(t.Context(), request, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	meta, err = reims.ReadCustomOpenCoreMeta(goldenGateTargetDir(a.cfg, request.Name, ""))
	if err != nil || !meta.LockedOpenCore || meta.Kind != "custom-opencore" || meta.Schema != 1 {
		t.Fatalf("driver create metadata = %+v, %v", meta, err)
	}
	if _, err := time.Parse(time.RFC3339, meta.CreatedAt); err != nil {
		t.Fatalf("driver create timestamp = %q: %v", meta.CreatedAt, err)
	}
}

func TestCreateVMRollsBackFailedCustomOpenCoreMarker(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	t.Setenv("REIMS_GG_TEST_FAIL", "custom-opencore-meta")
	opts := reims.CreateOpts{
		Name: "custom", CPUs: 1, SourceMode: "disk",
		Disk: filepath.Join(donor, "disk.qcow2"), DiskMode: "copy", OpenCore: filepath.Join(donor, "opencore.qcow2"),
	}
	if err := a.CreateVM(opts); err == nil || !strings.Contains(err.Error(), "record custom OpenCore metadata") {
		t.Fatalf("GUI create error = %v", err)
	}
	if err := config.Save(filepath.Join(a.cfg.DataRoot, "reims-go.json"), a.cfg); err != nil {
		t.Fatal(err)
	}
	if code := cli.Main([]string{"--data-root", a.cfg.DataRoot, "vm", "create", "--disk", opts.Disk,
		"--disk-mode", "copy", "--opencore", opts.OpenCore, "--guest-lang=", "custom-cli"}); code != 1 {
		t.Fatalf("CLI create exited %d, want 1", code)
	}
	adapter := macosdriver.NewReimsMacOSDriver(func() config.Config { return *a.cfg })
	request := driver.CreateRequest{Name: "custom-driver", Options: map[string]any{
		"disk": opts.Disk, "disk_mode": "copy", "opencore": opts.OpenCore,
	}}
	if err := adapter.Create(t.Context(), request, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "record custom OpenCore metadata") {
		t.Fatalf("driver create error = %v", err)
	}
	for _, name := range []string{opts.Name, "custom-cli", request.Name} {
		if _, err := os.Stat(goldenGateTargetDir(a.cfg, name, "")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("VM %s left behind after marker write failure: %v", name, err)
		}
	}
}

func TestGoldenGateValidatesHardwareBeforeInputs(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir(), Locale: "en-US"}}
	for _, input := range []goldengate.ImportOptions{
		{CPUs: -1},
		{Memory: "bad"},
		{Resolution: "invalid"},
		{GPU: filepath.Join(t.TempDir(), "missing.json")},
	} {
		_, importErr := a.ImportGoldenGateVM(input)
		_, buildErr := a.BuildGoldenGateVM(goldengate.BuildOptions{
			CPUs: input.CPUs, Memory: input.Memory, Resolution: input.Resolution, GPU: input.GPU,
		})
		if importErr == nil || buildErr == nil || importErr.Error() != buildErr.Error() ||
			strings.Contains(importErr.Error(), "invalid VM name") {
			t.Fatalf("invalid hardware %+v: import %v, build %v", input, importErr, buildErr)
		}
	}
}

func TestBuildGoldenGateVMRequiresOpenSSHBeforeAssembly(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	if free, ok := host.FreeGB(a.cfg.DataRoot); !ok || free < goldengate.MinBuildFreeGiB {
		t.Skipf("build validation requires %d GiB free", goldengate.MinBuildFreeGiB)
	}
	a.goldenGate.lookPath = func(name string) (string, error) {
		if name != "ssh" {
			t.Fatalf("looked up %q, want ssh", name)
		}
		return "", os.ErrNotExist
	}
	a.goldenGate.log = func(line string) {
		if strings.Contains(line, "Creating the independent Golden Gate target disk") {
			t.Error("target disk creation was reached without ssh")
		}
	}
	a.goldenGate.assemble = func(context.Context, goldenGateSession) error {
		t.Fatal("donor session was reached without ssh")
		return nil
	}
	_, err := a.BuildGoldenGateVM(goldengate.BuildOptions{
		Name: "built", DonorVM: "donor", SSHUser: "builder", DownloadIPSW: true,
		KDKPath: filepath.Join(donor, "vm.toml"),
	})
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "OpenSSH client (ssh) was not found in PATH") {
		t.Fatalf("build error = %v, want missing OpenSSH", err)
	}
}

func TestGoldenGateRejectsUnsuitableDonorsBeforeBuildInputs(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	active, err := rt.ResolveActive(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	job := &goldenGateJob{cfg: a.cfg, client: reims.NewClient(a.cfg, *active)}
	for _, name := range []string{"offline", "installer", "arm", "i440fx", "golden-gate"} {
		goldenGateTestWrite(t, filepath.Join(filepath.Dir(donor), name, "vm.toml"), "")
	}
	goldenGateTestWrite(t, filepath.Join(filepath.Dir(donor), "golden-gate", vmMacOSFileName), "Golden-Gate")
	for _, tc := range []struct {
		name, user, want string
	}{
		{"offline", "builder", "networking enabled"},
		{"installer", "builder", "installer ejected"},
		{"arm", "builder", "stopped x86-64 Tahoe VM"},
		{"i440fx", "builder", "stopped x86-64 Tahoe VM"},
		{"golden-gate", "builder", "stopped x86-64 Tahoe VM"},
		{"donor", "invalid user", "invalid SSH login"},
		{"donor", "", "--ssh-user"},
	} {
		opts := goldengate.BuildOptions{DonorVM: tc.name, SSHUser: tc.user}
		_, err := a.assembleGoldenGate(t.Context(), job, opts, "", goldengate.Manifest{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("donor %q with SSH user %q returned %v, want %q", tc.name, tc.user, err, tc.want)
		}
	}
}

func TestGoldenGateStatus(t *testing.T) {
	a, _ := goldenGateTestApp(t)
	status, err := (&App{cfg: &config.Config{DataRoot: t.TempDir()}}).GoldenGateStatus()
	if err != nil || status.Supported || status.Reason == "" {
		t.Fatalf("without runtime: %+v, %v", status, err)
	}
	locked := goldenGateTargetDir(a.cfg, "locked", "")
	goldenGateTestWrite(t, filepath.Join(locked, "vm.toml"), "")
	if err := reims.WriteCustomOpenCoreMeta(locked, reims.CustomOpenCoreMeta{LockedOpenCore: true}); err != nil {
		t.Fatal(err)
	}
	goldenGateTestWrite(t, filepath.Join(goldenGateTargetDir(a.cfg, "running", ""), "vm.toml"), "")
	for name, release := range map[string]string{
		"sonoma": "14.7", "sequoia": "sequoia", "goldengate": "goldengate", "macos27": "27.2.1",
		"golden-gate": "golden-gate", "build26b131": "26B131", "big-sur": "Big-Sur", "bigsur": "BigSur",
		"monterey": "Monterey", "ventura": "ventura", "sonoma-alias": "Sonoma", "catalina": "Catalina", "mojave": "Mojave",
		"arm": "Tahoe", "i440fx": "Tahoe",
		"tahoe": "26.7.3", "installer": "tahoe", "offline": "",
	} {
		dir := goldenGateTargetDir(a.cfg, name, "")
		goldenGateTestWrite(t, filepath.Join(dir, "vm.toml"), "")
		if err := writeVMMacOS(dir, release); err != nil {
			t.Fatal(err)
		}
	}
	prebuilt := filepath.Join(a.cfg.XDGDataDir(), "reims-ctl", "prebuilt", "kexts-fixture")
	for _, name := range []string{"Graft.kext", "RgfxGate.kext", "ReimsGraphics.kext"} {
		goldenGateTestWrite(t, filepath.Join(prebuilt, name, "Contents", "Info.plist"), "")
	}
	status, err = a.GoldenGateStatus()
	if err != nil || !status.Supported || status.Build != goldengate.DefaultBuild ||
		status.RuntimeCommit != "3731afd-p4" || !status.PrebuiltKextsReady || status.PrebuiltKextsDir != prebuilt ||
		!slices.Equal(status.StoppedDonorVMs, []string{"donor", "tahoe"}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
	t.Setenv("REIMS_GG_TEST_FAIL", "graphics")
	status, err = a.GoldenGateStatus()
	if err != nil || status.Supported || !strings.Contains(status.Reason, "reims-graphics-pci") {
		t.Fatalf("missing graphics device: %+v, %v", status, err)
	}
	active, err := rt.ResolveActive(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filepath.Dir(active.QemuPath()), "reims-vgpu-compile"+filepath.Ext(active.QemuPath()))); err != nil {
		t.Fatal(err)
	}
	status, err = a.GoldenGateStatus()
	if err != nil || status.Supported || !strings.Contains(status.Reason, "reims-vgpu-compile") {
		t.Fatalf("missing graphics compiler: %+v, %v", status, err)
	}
	for _, commit := range []string{"c953356", "3731afd-p3"} {
		goldenGateTestWrite(t, filepath.Join(active.Dir, "manifest.json"), fmt.Sprintf(`{"commit":%q,"channel":"stable"}`, commit))
		a.cfg.ActiveRuntime = commit
		status, err = a.GoldenGateStatus()
		if err != nil || status.Supported || !strings.Contains(status.Reason, "3731afd-p4") {
			t.Fatalf("older runtime %s: %+v, %v", commit, status, err)
		}
	}
}

func TestGoldenGateLockedOpenCore(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	a.initPlugins()
	t.Cleanup(func() { a.pluginMgr.Close() })
	meta := reims.CustomOpenCoreMeta{Schema: 1, Kind: "goldengate-26B131", LockedOpenCore: true}
	if err := reims.WriteCustomOpenCoreMeta(donor, meta); err != nil {
		t.Fatal(err)
	}
	if err := writeVMMacOS(donor, goldengate.DefaultMacOSVersion); err != nil {
		t.Fatal(err)
	}
	_, attachErr := a.AttachInstaller("donor", "recovery.img")
	_, downloadErr := a.DownloadAndAttachOnlineRecovery("donor", "latest")
	adapter := macosdriver.NewReimsMacOSDriver(func() config.Config { return *a.cfg })
	client, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	req := driver.SetRequest{Name: "donor", Changes: map[string]any{"graphics": "vmware-svga"}}
	if issues := adapter.ValidateSet(t.Context(), req); len(issues) != 1 || issues[0].Field != "graphics" {
		t.Fatalf("adapter accepted a graphics change: %+v", issues)
	}
	if issues, err := a.ValidateSet(reims.SetOpts{Name: "donor", Graphics: "vmware-svga"}); err != nil ||
		len(issues) != 1 || issues[0].Code != "locked_opencore" {
		t.Fatalf("app accepted a graphics change: %+v, %v", issues, err)
	}
	for _, err := range []error{
		a.EnterRecovery("donor"), a.ExitRecovery("donor"), a.FinishInstall("donor"),
		a.ApplyVMSettings(reims.SetOpts{Name: "donor", Graphics: "vmware-svga"}),
		attachErr, downloadErr, adapter.Set(t.Context(), req, io.Discard, io.Discard),
		client.UpdateOpenCore(t.Context(), "donor", true, io.Discard, io.Discard),
	} {
		if err == nil || !strings.Contains(err.Error(), "locked custom OpenCore") {
			t.Fatalf("expected locked OpenCore error, got %v", err)
		}
	}
	if err := a.ApplyVMSettings(reims.SetOpts{Name: "donor", CPUs: 2}); err != nil {
		t.Fatal(err)
	}
	if err := a.CloneVMCoW("donor", "clone"); err != nil {
		t.Fatal(err)
	}
	clone := goldenGateTargetDir(a.cfg, "clone", "")
	got, err := reims.ReadCustomOpenCoreMeta(clone)
	if err != nil || *got != meta || readVMMacOS(clone) != goldengate.DefaultMacOSVersion {
		t.Fatalf("clone markers: %+v, %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(clone, "opencore.qcow2"))
	if err != nil || string(data) != "opencore.qcow2" {
		t.Fatalf("clone OpenCore = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.ImagesDir(), "cow-clone.qcow2")); err != nil {
		t.Fatal(err)
	}
}

func TestGoldenGateImport(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	opts := goldengate.ImportOptions{
		Name: "imported", DiskPath: filepath.Join(donor, "disk.qcow2"), OpenCorePath: filepath.Join(donor, "opencore.qcow2"),
	}
	target := goldenGateTargetDir(a.cfg, opts.Name, "")
	for _, fail := range []string{"create", "set"} {
		t.Run(fail, func(t *testing.T) {
			t.Setenv("REIMS_GG_TEST_FAIL", fail)
			raw := opts
			raw.DiskPath = filepath.Join(donor, "source.raw")
			goldenGateTestWrite(t, raw.DiskPath, "existing raw disk")
			if _, err := a.ImportGoldenGateVM(raw); err == nil {
				t.Fatal("import succeeded despite injected failure")
			}
			if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed import left its VM directory: %v", err)
			}
			stages, err := filepath.Glob(filepath.Join(filepath.Dir(target), "goldengate-*"))
			if err != nil || len(stages) != 0 {
				t.Fatalf("failed import left a conversion directory: %v, %v", stages, err)
			}
		})
	}
	started := ""
	opts.Start = true
	opts.EFIDir = filepath.Join(a.cfg.TempDir(), "supplied-efi")
	for _, name := range []string{"EFI/BOOT/BOOTx64.efi", "EFI/OC/OpenCore.efi", "EFI/OC/config.plist", "EFI/OC/Kexts/HaoExec.kext/Contents/Info.plist"} {
		goldenGateTestWrite(t, filepath.Join(opts.EFIDir, filepath.FromSlash(name)), "fixture")
	}
	a.goldenGate.start = func(name string) error {
		started = name
		return errors.New("fixture start failure")
	}
	result, err := a.ImportGoldenGateVM(opts)
	if err != nil || result.Dir != target || result.StartError != "fixture start failure" || started != opts.Name || !reims.HasLockedOpenCore(target) {
		t.Fatalf("imported VM: %+v, %v, started %q", result, err, started)
	}
	if release := readVMMacOS(target); release != goldengate.DefaultMacOSVersion {
		t.Fatalf("imported macOS release = %q", release)
	}
	if data, err := os.ReadFile(result.OpenCorePath); err != nil || string(data) != "opencore.qcow2" {
		t.Fatalf("import replaced the supplied OpenCore: %q, %v", data, err)
	}
	for _, path := range []string{opts.OpenCorePath, opts.DiskPath} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != filepath.Base(path) {
			t.Fatalf("input %s = %q, %v", path, data, err)
		}
	}

	t.Run("EFI with APFS and no GPU injection", func(t *testing.T) {
		efiOnly := opts
		efiOnly.Name = "efi-only"
		efiOnly.OpenCorePath = ""
		efiOnly.Start = false
		const original = `<plist><dict><key>UEFI</key><dict>
<key>APFS</key><dict><key>GlobalConnect</key><false/></dict>
<key>Drivers</key><array><dict><key>Path</key><string>APFS.efi</string><key>Enabled</key><false/></dict></array>
</dict></dict></plist>`
		configPath := filepath.Join(opts.EFIDir, "EFI", "OC", "config.plist")
		goldenGateTestWrite(t, configPath, original)
		goldenGateTestWrite(t, filepath.Join(opts.EFIDir, "EFI", "OC", "Drivers", "apfs.efi"), "APFS")
		result, err := a.ImportGoldenGateVM(efiOnly)
		if err != nil {
			t.Fatal(err)
		}
		config, err := os.ReadFile(filepath.Join(result.EFIPath, "EFI", "OC", "config.plist"))
		want := strings.ReplaceAll(original, "<false/>", "<true/>")
		if err != nil || string(config) != want {
			t.Fatalf("imported APFS configuration = %s, %v", config, err)
		}
		if config, err := os.ReadFile(configPath); err != nil || string(config) != original {
			t.Fatalf("source APFS configuration = %s, %v", config, err)
		}
	})
}

func TestGoldenGateBuildAndRollback(t *testing.T) {
	a, donor := goldenGateTestApp(t)
	t.Setenv("VK_DRIVER_FILES", "inherited-icd.json")
	goldenGateTestWrite(t, filepath.Join(donor, sshUserFileName), "saved-user")
	prebuilt := filepath.Join(a.cfg.XDGDataDir(), "reims-ctl", "prebuilt", "kexts-fixture")
	for _, name := range []string{"Graft.kext", "RgfxGate.kext", "ReimsGraphics.kext"} {
		goldenGateTestWrite(t, filepath.Join(prebuilt, name, "Contents", "Info.plist"), "")
	}
	cache := filepath.Join(a.cfg.XDGCacheDir(), "goldengate")
	for _, name := range []string{"kernel_repair_efi.tar", "kernel_repair_binding.tar", "intel_commpage_abi.hpp", goldengate.PatcherSupportPkgFilename} {
		goldenGateTestWrite(t, filepath.Join(cache, "source-inputs", name), "fixture")
	}
	manifest := goldengate.DefaultManifest()
	var kdk string
	for _, assets := range [][]goldengate.UpstreamAsset{manifest.Assets, manifest.SystemAssets} {
		for index, asset := range assets {
			assets[index].SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("fixture")))
			if asset.ID == "kdk" {
				kdk = filepath.Join(cache, asset.Name)
				goldenGateTestWrite(t, kdk, "fixture")
				continue
			}
			goldenGateTestWrite(t, filepath.Join(cache, path.Base(asset.URL)), "fixture")
		}
	}
	ipsw := filepath.Join(cache, "UniversalMac_27.2.1_26B131_Restore.ipsw")
	var data bytes.Buffer
	zw := zip.NewWriter(&data)
	plist, err := zw.Create("Restore.plist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprint(plist, `<plist><dict><key>ProductVersion</key><string>27.2.1</string><key>ProductBuildVersion</key><string>26B131</string></dict></plist>`); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	goldenGateTestWrite(t, ipsw, data.String())
	info, err := a.InspectGoldenGateIPSW("")
	if err != nil || !info.Supported || info.Path != ipsw {
		t.Fatalf("cached IPSW = %+v, %v", info, err)
	}
	opts := goldengate.BuildOptions{
		Name: "built", DonorVM: "donor", KDKPath: kdk, DiskSize: "80 G", InjectReimsGPU: true,
		SSHUser: "explicit-user", WorkDir: a.cfg.TempDir(),
	}
	opts.IPSWPath = ipsw
	opts.Dir = goldenGateTargetDir(a.cfg, opts.Name, "")
	for i, asset := range manifest.SystemAssets {
		if asset.ID == "restore-ipsw" {
			manifest.SystemAssets[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(data.Bytes()))
		}
	}
	stamps := map[string]time.Time{}
	for _, name := range []string{"vm.toml", "disk.qcow2", "opencore.qcow2", "OVMF_VARS.fd"} {
		info, err := os.Stat(filepath.Join(donor, name))
		if err != nil {
			t.Fatal(err)
		}
		stamps[name] = info.ModTime()
	}
	failure := errors.New("fixture assembly error")
	for _, mode := range []string{"fail", "cancel", "no upload", "success"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a.goldenGate.ctx = ctx
			var sessionDir string
			a.goldenGate.assemble = func(ctx context.Context, session goldenGateSession) error {
				sessionDir = session.dir
				if !strings.Contains(session.script, "target=$(find_target 80)\n") {
					t.Error("guest script did not use the normalized target size")
				}
				for _, entry := range session.env {
					if key, _, _ := strings.Cut(entry, "="); strings.EqualFold(key, "VK_DRIVER_FILES") {
						t.Errorf("donor session inherited %q after unset", entry)
					}
				}
				join := strings.Join(session.args, "\n")
				if session.sshUser != "explicit-user" || strings.Count(join, "snapshot=on") != 2 || !strings.Contains(join, "snapshot=off") ||
					!strings.Contains(join, filepath.Join(session.dir, "OVMF_VARS.fd")) ||
					strings.Contains(join, filepath.Join(donor, "OVMF_VARS.fd")) ||
					slices.Contains(session.args, "-snapshot") {
					t.Fatal("donor paths or snapshot flags are not isolated")
				}
				if _, err := reims.LockVMOperation(donor); !errors.Is(err, reims.ErrVMOperationBusy) {
					t.Fatalf("donor lock during session: %v", err)
				}
				if mode == "fail" {
					return failure
				}
				if mode == "cancel" {
					cancel()
					return ctx.Err()
				}
				if mode == "no upload" {
					return nil
				}
				return uploadGoldenGateTestEFI(t, session.bridge)
			}
			result, err := a.runGoldenGateVM(a.cfg, opts.Name, opts.Dir, "vm-build-goldengate", false,
				func(ctx context.Context, job *goldenGateJob) (goldengate.ImportOptions, error) {
					return a.assembleGoldenGate(ctx, job, opts, cache, manifest)
				})
			target := goldenGateTargetDir(a.cfg, opts.Name, "")
			switch mode {
			case "fail":
				if !errors.Is(err, failure) {
					t.Fatalf("build error = %v", err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("build cancellation = %v", err)
				}
			case "no upload":
				if err == nil || !strings.Contains(err.Error(), "without uploading") {
					t.Fatalf("missing upload error = %v", err)
				}
			case "success":
				if err != nil || result.Dir != target || !reims.HasLockedOpenCore(target) ||
					readVMMacOS(target) != goldengate.DefaultMacOSVersion {
					t.Fatalf("build result = %+v, %v", result, err)
				}
				if err := goldengate.ValidateEFITree(result.EFIPath); err != nil {
					t.Fatal(err)
				}
				meta, err := reims.ReadCustomOpenCoreMeta(target)
				if err != nil || !meta.ReimsKextsInjected || meta.DonorVM != "donor" || meta.SourceIPSW != ipsw {
					t.Fatalf("build metadata = %+v, %v", meta, err)
				}
				if _, err := os.Stat(filepath.Join(result.EFIPath, "EFI", "OC", "Kexts", "ReimsGraphics.kext")); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "success" {
				if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed build left its VM directory: %v", err)
				}
			}
			if sessionDir == "" {
				t.Fatal("executor was never reached")
			}
			if _, err := os.Stat(sessionDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("session directory was not removed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(donor), "donor-set")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reims-ctl set was called for the donor: %v", err)
			}
			for name, stamp := range stamps {
				path := filepath.Join(donor, name)
				info, err := os.Stat(path)
				if err != nil || !info.ModTime().Equal(stamp) {
					t.Fatalf("donor file %s was modified: %v", name, err)
				}
				content := name
				if name == "vm.toml" {
					content = filepath.Join(donor, "disk.qcow2")
				}
				got, err := os.ReadFile(path)
				if err != nil || string(got) != content {
					t.Fatalf("donor file %s contents changed: %v", name, err)
				}
			}
		})
	}
}

func TestGoldenGateBuildInputCacheAndRelease(t *testing.T) {
	var data bytes.Buffer
	zw := zip.NewWriter(&data)
	plist, err := zw.Create("Restore.plist")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(plist, `<plist><dict><key>ProductVersion</key><string>27.2.1</string><key>ProductBuildVersion</key><string>26B131</string></dict></plist>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		io.WriteString(w, "pinned bytes")
	}))
	defer server.Close()
	dir := t.TempDir()
	cache := filepath.Join(dir, "new-cache")
	manifest := goldengate.Manifest{Assets: []goldengate.UpstreamAsset{{
		ID: "hao-patcher", Name: "patcher", URL: server.URL + "/patcher.tar.gz",
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("pinned bytes"))),
	}}}
	job := goldenGateJob{progress: func(goldengate.BuildStep, int, string) {}}
	opts := goldengate.BuildOptions{IPSWPath: filepath.Join(dir, "test.ipsw")}
	goldenGateTestWrite(t, opts.IPSWPath, data.String())
	inputs := []string{"kernel_repair_efi.tar", "kernel_repair_binding.tar", "intel_commpage_abi.hpp", goldengate.PatcherSupportPkgFilename}
	_, err = job.buildInputs(t.Context(), opts, cache, manifest)
	for _, name := range inputs {
		file := filepath.Join(cache, "source-inputs", name)
		if err == nil || !strings.Contains(err.Error(), file) || requests.Load() != 0 {
			t.Fatalf("missing source inputs error = %v, want %s and zero requests, got %d", err, file, requests.Load())
		}
		goldenGateTestWrite(t, file, "source input")
	}
	files, err := job.buildInputs(t.Context(), opts, cache, manifest)
	asset := filepath.Join(cache, "patcher.tar.gz")
	if err != nil || files["hao-patcher"] != asset || files["hao-release"] != "" || requests.Load() != 1 {
		t.Fatalf("build inputs = %v, %v, requests %d", files, err, requests.Load())
	}
	goldenGateTestWrite(t, asset, "corrupt")
	releaseDir := filepath.Join(dir, "candidate")
	opts.ReleaseManifestPath = filepath.Join(releaseDir, "custom.json")
	opts.ReleaseSignaturePath = filepath.Join(releaseDir, "custom.sig")
	goldenGateTestWrite(t, opts.ReleaseManifestPath, "{}")
	goldenGateTestWrite(t, opts.ReleaseSignaturePath, "signature")
	goldenGateTestWrite(t, opts.ReleaseManifestPath+".sig", "implicit signature")
	goldenGateTestWrite(t, filepath.Join(releaseDir, "directory.tar", "entry"), "nested")
	assetNames := []string{"bundle [1].tar.gz", "shim.dylib", "abi.hpp", "fl", "ripatch"}
	for _, name := range assetNames {
		goldenGateTestWrite(t, filepath.Join(releaseDir, name), name)
	}
	files, err = job.buildInputs(t.Context(), opts, cache, manifest)
	if err != nil || requests.Load() != 2 || files["hao-release"] != opts.ReleaseManifestPath || files["hao-release-signature"] != opts.ReleaseSignaturePath {
		t.Fatalf("signed inputs = %v, %v, requests %d", files, err, requests.Load())
	}
	opts.AllowUnsignedRelease = true
	files, err = job.buildInputs(t.Context(), opts, cache, manifest)
	if err != nil || requests.Load() != 2 || files["hao-release"] != opts.ReleaseManifestPath || files["hao-release-signature"] != "" {
		t.Fatalf("unsigned inputs = %v, %v, requests %d", files, err, requests.Load())
	}
	for _, name := range []string{"custom.json", "custom.sig", "custom.json.sig", "directory.tar"} {
		if files[goldengate.ReleaseAssetKeyPrefix+name] != "" {
			t.Errorf("unexpected release asset: %s", name)
		}
	}
	bridge, err := goldengate.StartLoopbackBridge(goldengate.BridgeOptions{
		Files: files, EFIDestPath: filepath.Join(dir, "EFI.tar.gz"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := bridge.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	for _, name := range assetNames {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, bridge.URL()+"/files/"+url.PathEscape(goldengate.ReleaseAssetKeyPrefix+name), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bridge.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(resp.Body)
		if err := errors.Join(err, resp.Body.Close()); err != nil || resp.StatusCode != http.StatusOK || string(contents) != name {
			t.Errorf("bridge asset %s: status %d, body %q, error %v", name, resp.StatusCode, contents, err)
		}
	}
}

func TestGoldenGateKDKBuildInputRequiresValidLocalFile(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		io.WriteString(w, "valid")
	}))
	defer server.Close()
	asset := goldengate.UpstreamAsset{
		ID: "kdk", Name: "25G342.dmg", URL: server.URL + "/25G342.dmg",
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("valid"))),
	}
	manifest := goldengate.Manifest{SystemAssets: []goldengate.UpstreamAsset{asset}}
	job := goldenGateJob{progress: func(goldengate.BuildStep, int, string) {}}
	opts := goldengate.BuildOptions{
		ReleaseManifestPath: filepath.Join(dir, "release.json"), AllowUnsignedRelease: true,
		KDKPath: filepath.Join(cache, asset.Name),
	}
	goldenGateTestWrite(t, opts.ReleaseManifestPath, "{}")
	for _, tc := range []struct {
		name, file, wantError string
		write, removed        bool
	}{
		{"missing", opts.KDKPath, "provide a valid local 25G342 KDK", false, true},
		{"corrupt cache", opts.KDKPath, "SHA-256 mismatch", true, true},
		{"corrupt user file", filepath.Join(dir, "local.dmg"), "SHA-256 mismatch", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts.KDKPath = tc.file
			if tc.write {
				goldenGateTestWrite(t, tc.file, "corrupt")
			}
			_, err := job.buildInputs(t.Context(), opts, cache, manifest)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || !strings.Contains(err.Error(), tc.file) || requests.Load() != 0 {
				t.Fatalf("KDK error = %v, requests = %d", err, requests.Load())
			}
			_, err = os.Stat(tc.file)
			if tc.removed && !errors.Is(err, os.ErrNotExist) || !tc.removed && err != nil {
				t.Fatalf("KDK file state: %v", err)
			}
		})
	}
}

func TestGoldenGateSessionQuitsQEMUAfterCancellation(t *testing.T) {
	a, _ := goldenGateTestApp(t)
	active, err := rt.ResolveActive(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	socket, err := reims.DonorQMPSocketPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(socket) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runGoldenGateSession(ctx, goldenGateSession{
			dir: dir, exe: active.QemuPath(), args: []string{socket}, qmpSocket: socket, writer: io.Discard,
		})
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(filepath.Join(dir, "qmp-ready")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("QEMU exited before cancellation: %v", err)
		case <-ctx.Done():
			t.Fatal("QMP did not become ready")
		case <-ticker.C:
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled session returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "qmp-quit")); err != nil {
		t.Fatalf("QMP quit was not observed: %v", err)
	}
}

func uploadGoldenGateTestEFI(t *testing.T, bridge *goldengate.LoopbackBridge) error {
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, contents := range map[string]string{
		"EFI/BOOT/BOOTx64.efi":                          "x",
		"EFI/OC/OpenCore.efi":                           "x",
		"EFI/OC/config.plist":                           "<plist><dict><key>Kernel</key><dict><key>Add</key><array/></dict></dict></plist>",
		"EFI/OC/Kexts/HaoExec.kext/Contents/Info.plist": "x",
	} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(contents))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, bridge.URL()+"/upload-efi", &archive)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bridge.Token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusNoContent {
		return errors.Join(fmt.Errorf("upload EFI: HTTP %d", res.StatusCode), res.Body.Close())
	}
	return res.Body.Close()
}
