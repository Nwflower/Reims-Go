package arm64driver

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestArm64RestoreHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_ARM64_RESTORE_HELPER") != "1" {
		return
	}
	args := os.Args
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i + 1
			break
		}
	}
	if idx < 0 || idx >= len(args) {
		os.Exit(2)
	}
	sub := args[idx:]
	flagVal := func(name string) string {
		for i := 0; i+1 < len(sub); i++ {
			if sub[i] == name {
				return sub[i+1]
			}
		}
		return ""
	}
	switch sub[0] {
	case "restore":
		dir := flagVal("--dir")
		_ = os.WriteFile(filepath.Join(dir, "disk.img"), []byte("RAW-APFS"), 0o600)
		_ = os.WriteFile(windowsVerbatimIfReserved(filepath.Join(dir, "aux.img.trimmed")), []byte("AUX-IMG"), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "isc.pre-eacs"), []byte("ISC"), 0o600)
		_ = os.WriteFile(windowsVerbatimIfReserved(filepath.Join(dir, "aux.pre-eacs")), []byte("AUX"), 0o600)
		restorePlist := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>Kernel</key><dict><key>Patch</key><array>
<dict><key>Identifier</key><string>test.anchor</string></dict>
</array></dict></dict></plist>`)
		_ = os.WriteFile(filepath.Join(dir, "config.cpio"), PackNewcCPIO([]CPIOEntry{{
			Name: "config.plist", Data: restorePlist, Mode: 0o100644,
		}}), 0o600)
		switch os.Getenv("REIMS_TEST_RESTORE_MODE") {
		case "too_long_done_exit0":
			fmt.Println(`{"event":"step","message":"` + strings.Repeat("x", 300*1024) + `"}`)
			fmt.Println(`{"event":"done","ecid":"0x1122334455667788","version":"27.2.1","build":"26B131"}`)
			os.Exit(0)
		case "too_long_exit1":
			fmt.Println(`{"event":"step","message":"` + strings.Repeat("y", 300*1024) + `"}`)
			os.Exit(1)
		case "hang":
			fmt.Println(`{"event":"progress","what":"Writing the main container","done":5000000,"total":20000000}`)
			time.Sleep(2 * time.Second) // outlives the killed .cmd wrapper on Windows
			os.Exit(1)
		case "no_receipt_exit0":
			fmt.Println(`{"event":"step","message":"finished without done"}`)
			os.Exit(0)
		}
		fmt.Println(`{"event":"step","message":"Signing tickets via Apple TSS"}`)
		fmt.Println(`{"event":"progress","what":"SystemOS","done":100,"total":100}`)
		fmt.Println(`{"event":"done","ecid":"0x1122334455667788","version":"27.2.1","build":"26B131"}`)
		os.Exit(0)
	case "finish-eacs":
		dir := flagVal("--dir")
		if os.Getenv("REIMS_TEST_RESTORE_MODE") == "interrupted" {
			if data, _ := os.ReadFile(filepath.Join(dir, "disk.img")); string(data) == "damaged!" {
				fmt.Fprintln(os.Stderr, "Error: macOS's first boot was cut short before it made its Data volume, and the VM holds no copy of the restored disk to start again from")
				os.Exit(1)
			}
		}
		countPath := filepath.Join(dir, ".fake-eacs-calls")
		raw, _ := os.ReadFile(countPath)
		n := len(raw) + 1
		_ = os.WriteFile(countPath, append(raw, 'x'), 0o600)
		switch n {
		case 1:
			fmt.Println(`{"status":"first_boot_left"}`)
		case 2:
			fmt.Println(`{"status":"boot_again","message":"retrying after eraser crash"}`)
		default:
			_ = os.Remove(filepath.Join(dir, "isc.pre-eacs"))
			_ = os.Remove(windowsVerbatimIfReserved(filepath.Join(dir, "aux.pre-eacs")))
			fmt.Println(`{"status":"ready"}`)
		}
		os.Exit(0)
	default:
		os.Exit(3)
	}
}

func writeFakeRestoreWrapper(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := "reims-restore"
	content := fmt.Sprintf("#!/bin/sh\nGO_WANT_ARM64_RESTORE_HELPER=1 exec '%s' -test.run=TestArm64RestoreHelperProcess -- \"$@\"\n", exe)
	if goruntime.GOOS == "windows" {
		name += ".cmd"
		content = fmt.Sprintf("@echo off\r\nset GO_WANT_ARM64_RESTORE_HELPER=1\r\n\"%s\" -test.run=TestArm64RestoreHelperProcess -- %%*\r\n", exe)
	}
	wrapper := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(wrapper, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func writeFakeIPSW(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("BuildManifest.plist")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>ProductVersion</key><string>27.2.1</string>
  <key>ProductBuildVersion</key><string>26B131</string>
  <key>SupportedProductTypes</key><array><string>VirtualMac2,1</string></array>
</dict></plist>`))
	_ = zw.Close()
	p := filepath.Join(t.TempDir(), "UniversalMac_27.2.1_26B131_Restore.ipsw")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestIPSWRestoreCreateAndEACSSupervision(t *testing.T) {
	dataRoot := t.TempDir()
	fwPath := filepath.Join(t.TempDir(), "ambrosia-0.1.5.bin")
	if err := os.WriteFile(fwPath, []byte("AMBROSIA"), 0o600); err != nil {
		t.Fatal(err)
	}
	assetsDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(assetsDir, "ReimsGraphics.elf"), []byte("ELF"), 0o600)
	for _, kext := range []string{"Graft-arm64e.kext", "ReimsGraphics.kext", "RgfxGate.kext"} {
		binDir := filepath.Join(assetsDir, kext, "Contents", "MacOS")
		_ = os.MkdirAll(binDir, 0o755)
		_ = os.WriteFile(filepath.Join(binDir, "bin"), []byte("macho"), 0o755)
	}

	t.Setenv("REIMS_ARM64_RESTORE_EXE", writeFakeRestoreWrapper(t))
	t.Setenv("REIMS_ARM64_FIRMWARE", fwPath)
	t.Setenv("REIMS_ARM64_ASSETS_DIR", assetsDir)

	drv := New(func() config.Config { return config.Config{DataRoot: dataRoot} }, driver.ConsoleFrameImages{})
	var logBuf, errBuf bytes.Buffer
	req := driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "fresh-arm64",
		Options: map[string]any{
			"restore_ipsw": writeFakeIPSW(t),
			"disk_size":    "64G",
			"cpus":         4,
			"memory":       "4G",
		},
	}
	if err := drv.Create(t.Context(), req, &logBuf, &errBuf); err != nil {
		t.Fatalf("Create from IPSW: %v\nlogs:\n%s\nerr:\n%s", err, logBuf.String(), errBuf.String())
	}
	if !strings.Contains(logBuf.String(), "Apple TSS") {
		t.Fatalf("missing streamed restore progress in logs: stdout=%q stderr=%q", logBuf.String(), errBuf.String())
	}

	info, err := drv.Show(t.Context(), "fresh-arm64")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if info.Phase != driver.PhaseInstaller {
		t.Fatalf("Phase = %q, want %q", info.Phase, driver.PhaseInstaller)
	}
	if need, err := drv.NeedsContinuation("fresh-arm64"); err != nil || !need {
		t.Fatalf("NeedsContinuation = (%v, %v), want true", need, err)
	}

	// A forced quit before Data exists leaves both writable media dirty.
	t.Setenv("REIMS_TEST_RESTORE_MODE", "interrupted")
	for _, file := range []string{"disk.img", "aux.img.trimmed"} {
		if err := os.WriteFile(windowsVerbatimIfReserved(filepath.Join(info.Directory, file)), []byte("damaged!"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate EACS attempt 1 (clean reset), attempt 2 (eraser crash), then final desktop boot.
	var starts atomic.Int32
	var live atomic.Bool
	var updates []driver.InstallUpdate
	err = drv.SuperviseInstall(t.Context(), "fresh-arm64", driver.SuperviseOptions{
		PollInterval:     10 * time.Millisecond,
		FirstBootTimeout: 5 * time.Second,
		OnUpdate: func(u driver.InstallUpdate) {
			updates = append(updates, u)
		},
		StartNext: func(_ context.Context) error {
			n := starts.Add(1)
			serialPath := filepath.Join(info.Directory, "logs", "fyrun-serial.log")
			_ = os.MkdirAll(filepath.Dir(serialPath), 0o700)
			switch n {
			case 1:
				// Attempt 1 exits promptly (guest EACS reset).
				live.Store(false)
			case 2:
				// Attempt 2 triggers eraser crash; KillProcess must stop it.
				_ = os.WriteFile(serialPath, []byte("AppleKeyStore: eraser crashed\n"), 0o600)
				live.Store(true)
			default:
				// Final desktop boot presents a ReimsGraphics frame.
				_ = os.WriteFile(serialPath, []byte("ReimsGraphics: present 1 shown, status 0\n"), 0o600)
				live.Store(true)
			}
			return nil
		},
		LivePID: func(_ string) (int, error) {
			if live.Load() {
				return 12345, nil
			}
			return 0, nil
		},
		KillProcess: func(_ string) error {
			live.Store(false)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("SuperviseInstall: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(info.Directory, "disk.img")); string(data) != "RAW-APFS" {
		t.Fatal("did not recover the restored disk")
	}
	if data, _ := os.ReadFile(windowsVerbatimIfReserved(filepath.Join(info.Directory, "aux.img.trimmed"))); string(data) != "AUX" {
		t.Fatal("did not reset AUX")
	}
	if _, err := os.Stat(filepath.Join(info.Directory, ".eacs-seed.img")); !os.IsNotExist(err) {
		t.Error("left a temporary seed disk after setup")
	}
	if starts.Load() != 3 {
		t.Fatalf("starts = %d, want 3 (2 EACS + 1 desktop)", starts.Load())
	}
	if len(updates) == 0 || !updates[len(updates)-1].Done {
		raw, _ := json.Marshal(updates)
		t.Fatalf("expected terminal Done update, got %s", raw)
	}

	after, err := readProfile(info.Directory)
	if err != nil {
		t.Fatalf("readProfile after supervise: %v", err)
	}
	if after.InstallState != nil {
		t.Fatalf("InstallState not cleared: %+v", after.InstallState)
	}
	if after.ConfigBlob != "Config-full.cpio@0x120000000" {
		t.Fatalf("ConfigBlob = %q, want Config-full.cpio@0x120000000", after.ConfigBlob)
	}
	if need, _ := drv.NeedsContinuation("fresh-arm64"); need {
		t.Fatal("NeedsContinuation still true after completion")
	}
}

func TestZeroEnvResolutionFromInstalledFyRunRuntime(t *testing.T) {
	if goruntime.GOOS != "windows" || goruntime.GOARCH != "amd64" {
		t.Skip("Windows x64 FyRun ARM64 runtime layout test")
	}
	for _, envName := range []string{
		"REIMS_FYRUN_EXE",
		"REIMS_FYRUN_GPU_DLL",
		"REIMS_ARM64_RESTORE_EXE",
		"REIMS_ARM64_ASSETS_DIR",
	} {
		t.Setenv(envName, "")
	}

	cfg := config.Config{DataRoot: t.TempDir()}
	archivePath := filepath.Join(t.TempDir(), "fyrun-runtime-windows-x86_64-7d941c9.zip")
	const prefix = "fyrun-runtime-windows-x86_64-7d941c9"
	payload := map[string]string{
		"bin/fyrun.exe":                                               "FYRUN-EXE",
		"bin/reims_vgpu_c.dll":                                        "VGPU-DLL",
		"bin/reims-restore.exe":                                       "RESTORE-EXE",
		"share/ReimsGraphics.rom":                                     "Q35-ROM",
		"share/arm64/ReimsGraphics.elf":                               "\x7fELF-ARM64",
		"share/arm64/Graft-arm64e.kext/Contents/Info.plist":           "<plist/>",
		"share/arm64/Graft-arm64e.kext/Contents/MacOS/Graft":          "GRAFT-BIN",
		"share/arm64/ReimsGraphics.kext/Contents/Info.plist":          "<plist/>",
		"share/arm64/ReimsGraphics.kext/Contents/MacOS/ReimsGraphics": "RGFX-BIN",
		"share/arm64/RgfxGate.kext/Contents/Info.plist":               "<plist/>",
		"share/arm64/RgfxGate.kext/Contents/MacOS/RgfxGate":           "GATE-BIN",
	}
	payload["share/x86/set.toml"] = "x86 manifest"
	for _, name := range []string{"Graft", "ReimsGraphics", "RgfxGate"} {
		payload["share/x86/"+name+".kext/Contents/Info.plist"] = "<plist/>"
		payload["share/x86/"+name+".kext/Contents/MacOS/"+name] = name
	}
	sums := make(map[string]string, len(payload))
	for rel, body := range payload {
		h := sha256.Sum256([]byte(body))
		sums[rel] = hex.EncodeToString(h[:])
	}
	manifest := rt.Manifest{
		SchemaVersion: 2,
		Name:          "FyRun",
		Kind:          rt.FyRunKind,
		RuntimeAPI:    rt.FyRunRuntimeAPI,
		Platform:      "windows-x86_64",
		Commit:        "7d941c9",
		License:       "AGPL-3.0-only",
		SourcePackage: "fyrun-src-7d941c9.tar.gz",
		Capabilities: []string{
			rt.FyRunMacOSCapability,
			rt.FyRunArm64MacOSCapability,
			rt.FyRunArm64RestoreCapability,
		},
		SHA256: sums,
	}
	manifestRaw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	zf, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	writeEntry := func(rel, body string) {
		w, err := zw.Create(prefix + "/" + rel)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry("manifest.json", string(manifestRaw))
	for rel, body := range payload {
		writeEntry(rel, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	inst, err := rt.InstallFromArchive(&cfg, archivePath)
	if err != nil {
		t.Fatalf("InstallFromArchive: %v", err)
	}
	if err := inst.CheckFyRunArm64Restore(); err != nil {
		t.Fatalf("CheckFyRunArm64Restore: %v", err)
	}

	mgr := fyrun.Manager{Config: &cfg}
	exe, rtDir, err := mgr.ResolveArm64Executable()
	if err != nil {
		t.Fatalf("ResolveArm64Executable without env: %v", err)
	}
	if exe != filepath.Join(inst.Dir, "bin", "fyrun.exe") || rtDir != inst.Dir {
		t.Fatalf("ResolveArm64Executable = (%q, %q), want under %q", exe, rtDir, inst.Dir)
	}
	gpuDLL, err := mgr.ResolveArm64Graphics(rtDir)
	if err != nil || gpuDLL != filepath.Join(inst.Dir, "bin", "reims_vgpu_c.dll") {
		t.Fatalf("ResolveArm64Graphics without env = (%q, %v)", gpuDLL, err)
	}
	restoreExe, err := ResolveRestoreHelper(cfg)
	if err != nil || restoreExe != filepath.Join(inst.Dir, "bin", "reims-restore.exe") {
		t.Fatalf("ResolveRestoreHelper without env = (%q, %v)", restoreExe, err)
	}
	assetsDir := ResolveAssetsDir(cfg)
	if assetsDir != filepath.Join(inst.Dir, "share", "arm64") {
		t.Fatalf("ResolveAssetsDir without env = %q, want %q", assetsDir, filepath.Join(inst.Dir, "share", "arm64"))
	}

	// Verify AssembleAmbrosiaBundles consumes the bundled share/arm64 directory directly.
	vmDir := t.TempDir()
	restoreCPIO := PackNewcCPIO([]CPIOEntry{{
		Name: "config.plist",
		Data: []byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Kernel</key><dict><key>Patch</key><array></array></dict></dict></plist>`),
		Mode: 0o100644,
	}})
	if err := os.WriteFile(filepath.Join(vmDir, "config.cpio"), restoreCPIO, 0o600); err != nil {
		t.Fatal(err)
	}
	_, fullCfg, err := AssembleAmbrosiaBundles(vmDir, assetsDir)
	if err != nil {
		t.Fatalf("AssembleAmbrosiaBundles from bundled runtime share/arm64: %v", err)
	}
	if fullCfg == "" {
		t.Fatal("expected Config-full.cpio from bundled runtime share/arm64")
	}
	rawFull, err := os.ReadFile(fullCfg)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := ReadNewcCPIO(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Drivers/ReimsGraphics.elf",
		"Kexts/Graft.kext/Contents/MacOS/Graft",
		"Kexts/ReimsGraphics.kext/Contents/MacOS/ReimsGraphics",
		"Kexts/RgfxGate.kext/Contents/MacOS/RgfxGate",
	} {
		if len(entries[want]) == 0 {
			t.Fatalf("Config-full.cpio missing %s", want)
		}
	}
}

func TestRunRestoreHelperScanErrorsAndKeepDir(t *testing.T) {
	helper := writeFakeRestoreWrapper(t)
	ipsw := writeFakeIPSW(t)
	cases := []struct {
		mode       string
		wantErr    error
		wantKeep   bool
		rejectText string
	}{
		{
			mode:       "too_long_done_exit0",
			wantErr:    bufio.ErrTooLong,
			wantKeep:   true,
			rejectText: "without returning a restore receipt",
		},
		{
			mode:       "too_long_exit1",
			wantErr:    bufio.ErrTooLong,
			wantKeep:   false,
			rejectText: "without returning a restore receipt",
		},
		{
			mode:     "no_receipt_exit0",
			wantKeep: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("REIMS_TEST_RESTORE_MODE", tc.mode)
			vmDir := t.TempDir()
			_, err := runRestoreHelper(t.Context(), helper, ipsw, vmDir, 64, "", nil, nil)
			if err == nil {
				t.Fatal("expected error from runRestoreHelper")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.rejectText != "" && strings.Contains(err.Error(), tc.rejectText) {
				t.Fatalf("err %q masked real cause with %q", err.Error(), tc.rejectText)
			}
			if errors.Is(err, errRestoreKeepDir) != tc.wantKeep {
				t.Fatalf("errRestoreKeepDir = %v, want %v (err=%v)", errors.Is(err, errRestoreKeepDir), tc.wantKeep, err)
			}
		})
	}
}

func TestCreateFromIPSWPreservesDirOnLongRestoreOutput(t *testing.T) {
	helper := writeFakeRestoreWrapper(t)
	ipsw := writeFakeIPSW(t)
	fwPath := filepath.Join(t.TempDir(), "ambrosia.bin")
	if err := os.WriteFile(fwPath, []byte("AMBROSIA"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REIMS_ARM64_RESTORE_EXE", helper)
	t.Setenv("REIMS_TEST_RESTORE_MODE", "too_long_done_exit0")

	dataRoot := t.TempDir()
	cfg := config.Config{DataRoot: dataRoot}
	drv := New(func() config.Config { return cfg }, driver.ConsoleFrameImages{})
	err := drv.createFromIPSW(t.Context(), driver.CreateRequest{
		Name: "keep-on-err",
		Options: map[string]any{
			"restore_ipsw": ipsw,
			"firmware":     fwPath,
		},
	}, nil, nil)
	if !errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("createFromIPSW err = %v, want bufio.ErrTooLong", err)
	}
	dir, derr := drv.vmDir("keep-on-err")
	if derr != nil {
		t.Fatal(derr)
	}
	if _, serr := os.Stat(filepath.Join(dir, "disk.img")); serr != nil {
		t.Fatalf("restored disk.img was deleted after stdout ErrTooLong: %v", serr)
	}
}

func TestExtractKernelPatchXMLRejectsMalformedPatch(t *testing.T) {
	if _, err := extractKernelPatchXML([]byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>Kernel</key><dict><key>Patch</key><dict/></dict></dict></plist>`)); err == nil {
		t.Fatal("expected error when Kernel/Patch is not an array")
	}
	if _, err := extractKernelPatchXML([]byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>Kernel</key><dict><key>Patch</key><array></dict></dict></plist>`)); err == nil {
		t.Fatal("expected error when Kernel/Patch array is unclosed")
	}
	got, err := extractKernelPatchXML([]byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>Kernel</key><dict><key>Patch</key><array/></dict></dict></plist>`))
	if err != nil || got != "" {
		t.Fatalf("empty Patch array = (%q, %v), want (\"\", nil)", got, err)
	}
	got, err = extractKernelPatchXML([]byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>Other</key><dict/></dict></plist>`))
	if err != nil || got != "" {
		t.Fatalf("missing Kernel dict = (%q, %v), want (\"\", nil)", got, err)
	}
}

type cancelOnWrite struct {
	strings.Builder
	cancel context.CancelFunc
}

func (w *cancelOnWrite) Write(p []byte) (int, error) {
	defer w.cancel()
	return w.Builder.Write(p)
}

func TestCanceledRestoreReportsCancellationNotTheKilledHelper(t *testing.T) {
	helper := writeFakeRestoreWrapper(t)
	t.Setenv("REIMS_TEST_RESTORE_MODE", "hang")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &cancelOnWrite{cancel: cancel}
	_, err := runRestoreHelper(ctx, helper, writeFakeIPSW(t), t.TempDir(), 64, "", out, nil)
	if !errors.Is(err, context.Canceled) || errors.Is(err, errRestoreKeepDir) || strings.Contains(err.Error(), "exit status") {
		t.Fatalf("err = %v", err)
	}
	u, ok := host.ParseCtlLine(out.String())
	if !ok || u.Kind != host.KindProgress || u.Step != "Writing the main container" || u.Percent != 25 || u.Total != 20_000_000 {
		t.Fatalf("progress line %q parsed as %+v", out.String(), u)
	}
}
