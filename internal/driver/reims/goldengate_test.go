package reims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestValidateCustomOpenCoreMissingFilesLocale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencore.qcow2")
	opts := CreateOpts{Name: "guest", CPUs: 1, OpenCore: path}
	for _, loc := range []i18n.Locale{"zh-CN", "zh-TW", "ZH-HK", "en-US"} {
		t.Run(string(loc), func(t *testing.T) {
			issues := ValidateCreateLocalized(opts, host.Report{}, loc)
			var missing []string
			for _, issue := range issues {
				if issue.Field != "opencore" {
					continue
				}
				prefix := "自定义 OpenCore 需要文件"
				if loc == "en-US" {
					prefix = "Custom OpenCore requires a regular file"
				}
				if !strings.HasPrefix(issue.Message, prefix) {
					t.Errorf("unexpected message: %s", issue.Message)
				}
				missing = append(missing, filepath.Base(issue.Params["path"].(string)))
			}
			if !slices.Equal(missing, []string{"opencore.qcow2", "OVMF_CODE.fd", "OVMF_VARS.fd"}) {
				t.Fatalf("missing files = %v", missing)
			}
		})
	}
}

func TestCustomOpenCoreMeta(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".reims-go-custom-opencore.json")
	if _, err := ReadCustomOpenCoreMeta(dir); !errors.Is(err, os.ErrNotExist) || HasLockedOpenCore(dir) {
		t.Fatalf("missing metadata: error = %v, locked = %t", err, HasLockedOpenCore(dir))
	}
	want := CustomOpenCoreMeta{
		Schema: 1, Kind: "goldengate-26B131", Build: "26B131",
		LockedOpenCore: true, ReimsKextsInjected: true, DonorVM: "Tahoe donor",
		SourceIPSW: "Golden Gate.ipsw", CreatedAt: "2026-12-01T00:00:00Z",
	}
	if err := WriteCustomOpenCoreMeta(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCustomOpenCoreMeta(dir)
	if err != nil || *got != want || !HasLockedOpenCore(dir) {
		t.Fatalf("metadata = %+v, %v, want %+v and locked", got, err, want)
	}
	original, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before, statErr := original.Stat()
	if err := errors.Join(statErr, original.Close()); err != nil {
		t.Fatal(err)
	}
	want.LockedOpenCore = false
	if err := WriteCustomOpenCoreMeta(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err = ReadCustomOpenCoreMeta(dir)
	if err != nil || *got != want || HasLockedOpenCore(dir) {
		t.Fatalf("metadata after replacement = %+v, %v, want %+v and unlocked", got, err, want)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("metadata update reused the original file")
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCustomOpenCoreMeta(dir); err == nil || HasLockedOpenCore(dir) {
		t.Fatalf("malformed metadata: error = %v, locked = %t", err, HasLockedOpenCore(dir))
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("metadata directory contents = %v, %v", entries, err)
	}
}

func TestWriteCustomOpenCoreMetaCleansUpFailedReplacement(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, CustomOpenCoreMetaFileName)
	if err := os.Mkdir(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteCustomOpenCoreMeta(dir, CustomOpenCoreMeta{LockedOpenCore: true}); err == nil {
		t.Fatal("expected failure replacing a directory")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != CustomOpenCoreMetaFileName {
		t.Fatalf("failed replacement changed directory contents: %v, %v", entries, err)
	}
}

func TestPrepareDonorTempOVMFVars(t *testing.T) {
	donor, session := t.TempDir(), t.TempDir()
	src := filepath.Join(donor, "OVMF_VARS.fd")
	if _, err := PrepareDonorTempOVMFVars(donor, session); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copy with missing source = %v", err)
	}
	if err := os.WriteFile(src, []byte("donor variables"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst, err := PrepareDonorTempOVMFVars(donor, session)
	if err != nil || dst != filepath.Join(session, "OVMF_VARS.fd") {
		t.Fatalf("copy path = %q, %v", dst, err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "donor variables" {
		t.Fatalf("copied variables = %q, %v", got, err)
	}
	if err := os.WriteFile(dst, []byte("session variables"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareDonorTempOVMFVars(donor, session); !errors.Is(err, os.ErrExist) {
		t.Fatalf("copy over an existing session file = %v", err)
	}
	if _, err := PrepareDonorTempOVMFVars(donor, donor); !errors.Is(err, os.ErrExist) {
		t.Fatalf("copy over donor firmware = %v", err)
	}
	if got, err := os.ReadFile(src); err != nil || string(got) != "donor variables" {
		t.Fatalf("donor variables = %q, %v", got, err)
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "session variables" {
		t.Fatalf("session variables = %q, %v", got, err)
	}
}

const donorCommandScript = `#!/bin/sh
# exec in a comment
export REIMS_VGPU_WINDOW=1
export VK_DRIVER_FILES="D:\\GPU Drivers\\icd.json"
exec "C:\\Program Files\\reims\\qemu-system-x86_64.exe" \
  -name 'Rei'\''s Tahoe VM' \
  -drive "if=pflash,format=raw,readonly=on,file=D:\\Donor VM\\OVMF_CODE.fd" \
  -drive "if=pflash,format=raw,file=D:\\Donor VM\\OVMF_VARS.fd" \
  -device 'ich9-ahci,id=sata,addr=0x2' \
  -drive 'id=opencore,if=none,format=qcow2,file=D:\Donor VM\opencore.qcow2,snapshot=on' \
  -device 'ide-hd,bus=sata.2,drive=opencore' \
  -drive "id=disk,if=none,format=qcow2,file=D:\\Donor VM\\disk,,main.qcow2,snapshot=off" \
  -device 'ide-hd,bus=sata.3,drive=disk' \
  -netdev 'user,id=net0,ipv6=off,hostfwd=tcp:127.0.0.1:8080-:80' \
  -drive 'if=none,id=reimstools,file=D:\Donor VM\tools.img' \
  -device 'usb-storage,drive=reimstools,id=reimstools-dev' \
  -drive 'if=none,id=reimshelp,file=help.img' \
  -device 'usb-storage,drive=reimshelp,id=reimshelp-dev' \
  -drive 'if=none,id=extra,file=data.qcow2,snapshot=off' \
  -drive 'if=none,id=read-only,file=read-only.img,readonly=on' \
  -pidfile "D:\\Donor VM\\qemu.pid" \
  -qmp "unix:D:\\Donor VM\\qmp.sock,server=on,wait=off" \
  -serial "file:D:\\Donor VM\\serial.log"
`

func TestParseCommandScript(t *testing.T) {
	script := `#!/bin/sh
export REIMS_VGPU_WINDOW=1
unset REIMS_VGPU_WINDOW REIMS_VGPU_UNUSED
unset REIMS_VGPU_UNUSED REIMS_VGPU_REEXPORTED
export REIMS_VGPU_REEXPORTED=
export VK_DRIVER_FILES="D:\\GPU Drivers\\icd.json"
exec "D:\\Reims Runtime\\qemu-system-x86_64.exe" \
  -name "macOS 27" -display sdl
`
	argv, setEnv, unsetEnv, err := ParseCommandScript(strings.ReplaceAll(script, "\n", "\r\n"))
	if want := []string{`D:\Reims Runtime\qemu-system-x86_64.exe`, "-name", "macOS 27", "-display", "sdl"}; err != nil || !slices.Equal(argv, want) {
		t.Fatalf("argv = %q, error = %v, want %q", argv, err, want)
	}
	if want := map[string]string{"VK_DRIVER_FILES": `D:\GPU Drivers\icd.json`, "REIMS_VGPU_REEXPORTED": ""}; !reflect.DeepEqual(setEnv, want) {
		t.Errorf("exports = %v, want %v", setEnv, want)
	}
	if want := []string{"REIMS_VGPU_WINDOW", "REIMS_VGPU_UNUSED"}; !slices.Equal(unsetEnv, want) {
		t.Errorf("unsets = %q, want %q", unsetEnv, want)
	}
	env := ApplyEnvChanges([]string{"REIMS_VGPU_WINDOW=1", "REIMS_VGPU_REEXPORTED=old", "UNCHANGED=1", "=C:=C:\\work"}, setEnv, unsetEnv)
	wantEnv := []string{"UNCHANGED=1", "=C:=C:\\work", "REIMS_VGPU_REEXPORTED=", `VK_DRIVER_FILES=D:\GPU Drivers\icd.json`}
	if !slices.Equal(slices.Sorted(slices.Values(env)), slices.Sorted(slices.Values(wantEnv))) {
		t.Errorf("child environment = %q, want %q", env, wantEnv)
	}
}

func TestBuildDonorSessionCommandTempOpenCore(t *testing.T) {
	opts := DonorSessionOpts{
		SessionDir: "session", TempOVMFVarsPath: "session/OVMF_VARS.fd",
		TempOpenCorePath: "session/OpenCore, temporary.qcow2", TargetDiskPath: "target.qcow2",
	}
	original := `id=opencore,if=none,format=qcow2,file=D:\Donor VM\opencore.qcow2,snapshot=on`
	for _, suffix := range []string{"snapshot=on", "readonly=on"} {
		script := strings.Replace(donorCommandScript, original, strings.TrimSuffix(original, "snapshot=on")+suffix, 1)
		_, args, _, _, err := BuildDonorSessionCommand(script, opts)
		want := "id=opencore,if=none,format=qcow2,file=session/OpenCore,, temporary.qcow2," + suffix
		if err != nil || !slices.Contains(args, want) || slices.Contains(args, original) {
			t.Errorf("OpenCore drive arguments = %q, error = %v, want %q", args, err, want)
		}
	}
	for _, path := range []string{opts.TargetDiskPath, opts.TempOVMFVarsPath, `D:\Donor VM\opencore.qcow2`, `D:\Donor VM\disk,main.qcow2`, "help.img"} {
		opts.TempOpenCorePath = path
		if _, _, _, _, err := BuildDonorSessionCommand(donorCommandScript, opts); err == nil || !strings.Contains(err.Error(), "must differ") {
			t.Errorf("using %q as temporary OpenCore: %v", path, err)
		}
	}
}

const lockedQEMUFailure = "WHPX: No accelerator found\n"

func TestStartOpenCore(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode  string
		calls string
	}{
		{"locked", "show\ncommand\n"},
		{"early exit", "show\ncommand\n"},
		{"compat early exit", "show\nshow\ncommand\n"},
		{"running", "show\n"},
		{"unlocked", "show\nstart\n"},
		{"corrupt metadata", "show\n"},
		{"cancel startup", "show\ncommand\n"},
		{"pidfile timeout", "show\ncommand\n"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			dir := t.TempDir()
			pidfile := filepath.Join(dir, "custom.pid")
			logDir := filepath.Join(dir, "logs")
			if err := os.Mkdir(logDir, 0o700); err != nil {
				t.Fatal(err)
			}
			opencore := filepath.Join(dir, "opencore.qcow2")
			logPath := filepath.Join(logDir, "qemu.log")
			rotatedLogPath := filepath.Join(logDir, "qemu.1.log")
			sockets := []string{filepath.Join(dir, "qmp.sock"), filepath.Join(dir, "test,qmp.sock"), filepath.Join(dir, "reboot.sock")}
			for path, data := range map[string]string{
				opencore: "custom OpenCore", logPath: "previous run", rotatedLogPath: "older run",
				pidfile: "stale", sockets[0]: "stale", sockets[1]: "stale", sockets[2]: "stale",
			} {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.mode {
			case "corrupt metadata":
				if err := os.WriteFile(filepath.Join(dir, CustomOpenCoreMetaFileName), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "unlocked":
			default:
				if err := WriteCustomOpenCoreMeta(dir, CustomOpenCoreMeta{LockedOpenCore: true}); err != nil {
					t.Fatal(err)
				}
			}
			window, driver := "REIMS_VGPU_WINDOW", "VK_DRIVER_FILES"
			if runtime.GOOS == "windows" {
				window, driver = strings.ToLower(window), strings.ToLower(driver)
			}
			client := Client{Binary: binary, Locale: i18n.EnUS, Env: append(os.Environ(),
				"REIMS_TEST_LOCKED_DIR="+dir, "REIMS_TEST_LOCKED_MODE="+tc.mode,
				window+"=1", driver+"=old", "REIMS_VGPU_WINDOW_FIXED_MODE=1",
				"REIMS_VGPU_CLOSE_REQUEST_PATH="+filepath.Join(dir, "close-request"), "TEMP="+dir,
			)}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			release := filepath.Join(dir, "release")
			t.Cleanup(func() {
				if err := os.WriteFile(release, nil, 0o600); err != nil {
					t.Error(err)
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					err := os.Remove(logPath)
					if err == nil || errors.Is(err, os.ErrNotExist) {
						return
					}
					if time.Now().After(deadline) {
						t.Errorf("remove QEMU log after release: %v", err)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			})
			if tc.mode == "cancel startup" {
				go func() {
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-ctx.Done():
							return
						case <-ticker.C:
							if _, err := os.Stat(filepath.Join(dir, "starting")); err == nil {
								cancel()
								return
							}
						}
					}
				}()
			}
			if tc.mode == "pidfile timeout" {
				original := lockedStartPIDTimeout
				lockedStartPIDTimeout = time.Second
				t.Cleanup(func() { lockedStartPIDTimeout = original })
			}
			var stdout, stderr bytes.Buffer
			var startErr error
			if tc.mode == "compat early exit" {
				startErr = client.StartWithCompat(ctx, "Golden Gate", &stdout, &stderr, nil)
			} else {
				startErr = client.Start(ctx, "Golden Gate", &stdout, &stderr)
			}
			cancel()
			read := func(path string) string {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			if got := read(filepath.Join(dir, "commands")); got != tc.calls {
				t.Errorf("reims-ctl calls = %q, want %q", got, tc.calls)
			}
			if got := read(opencore); got != "custom OpenCore" {
				t.Errorf("opencore.qcow2 = %q", got)
			}
			switch tc.mode {
			case "locked":
				if startErr != nil {
					t.Fatalf("Start: %v, stderr = %q", startErr, stderr.String())
				}
				pid := read(pidfile)
				if _, err := strconv.Atoi(pid); err != nil || !strings.Contains(stdout.String(), "QEMU PID "+pid) {
					t.Errorf("pidfile = %q, stdout = %q", pid, stdout.String())
				}
				if got := read(logPath); !strings.Contains(got, "fake QEMU started") {
					t.Errorf("QEMU log = %q", got)
				}
				if got := read(rotatedLogPath); got != "previous run" {
					t.Errorf("rotated QEMU log = %q", got)
				}
				if err := os.WriteFile(release, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(3 * time.Second)
				for !strings.Contains(read(logPath), "fake QEMU finished") {
					if time.Now().After(deadline) {
						t.Fatal("QEMU did not survive context cancellation")
					}
					time.Sleep(10 * time.Millisecond)
				}
			case "early exit", "compat early exit":
				var exitErr *exec.ExitError
				if !errors.As(startErr, &exitErr) || exitErr.ExitCode() != 7 || stderr.String() != lockedQEMUFailure || read(logPath) != lockedQEMUFailure {
					t.Errorf("early exit = %v, stderr = %q, log = %q", startErr, stderr.String(), read(logPath))
				}
				if tc.mode == "compat early exit" && !strings.Contains(fmt.Sprint(startErr), i18n.T(client.Locale, "err.whpx_no_hypervisor")) {
					t.Errorf("missing WHPX diagnosis: %v", startErr)
				}
			case "running":
				if startErr == nil || startErr.Error() != "Golden Gate is already running" {
					t.Errorf("already running error = %v", startErr)
				}
			case "unlocked":
				if startErr != nil {
					t.Fatal(startErr)
				}
			case "corrupt metadata":
				if startErr == nil || !strings.Contains(startErr.Error(), CustomOpenCoreMetaFileName) {
					t.Errorf("expected metadata error, got %v", startErr)
				}
			case "cancel startup", "pidfile timeout":
				if tc.mode == "cancel startup" && !errors.Is(startErr, context.Canceled) {
					t.Errorf("startup cancellation = %v", startErr)
				}
				if tc.mode == "pidfile timeout" {
					if want := "QEMU for Golden Gate did not write pidfile within 1s"; fmt.Sprint(startErr) != want {
						t.Errorf("startup timeout = %v, want %q", startErr, want)
					}
					if stderr.String() != "fake QEMU started\n" {
						t.Errorf("startup diagnostics = %q", stderr.String())
					}
				}
				for _, path := range append(sockets, pidfile) {
					if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("startup artifact %q was not removed: %v", path, err)
					}
				}
				if got := read(logPath); got != "fake QEMU started\n" {
					t.Errorf("QEMU log = %q", got)
				}
				if err := os.Remove(logPath); err != nil {
					t.Errorf("QEMU still has its log open: %v", err)
				}
			}
		})
	}
}

func TestStartLockedOpenCoreMissingDirectory(t *testing.T) {
	err := (&Client{}).startLockedOpenCore(t.Context(), VMDetail{Name: "Golden Gate"}, nil, nil)
	if want := "missing VM directory for Golden Gate"; fmt.Sprint(err) != want {
		t.Errorf("missing directory error = %v, want %q", err, want)
	}
}

func TestLockedOpenCoreHelperProcess(t *testing.T) {
	dir := os.Getenv("REIMS_TEST_LOCKED_DIR")
	if dir == "" {
		return
	}
	args := os.Args[3:]
	mode := os.Getenv("REIMS_TEST_LOCKED_MODE")
	if args[0] == "fake-qemu" {
		if mode == "early exit" || mode == "compat early exit" {
			fmt.Fprint(os.Stderr, lockedQEMUFailure)
			os.Exit(7)
		}
		if _, exists := os.LookupEnv("REIMS_VGPU_WINDOW"); exists {
			t.Fatal("REIMS_VGPU_WINDOW was not unset")
		}
		for key, want := range map[string]string{
			"VK_DRIVER_FILES": "new ICD", "REIMS_VGPU_WINDOW_FIXED_MODE": "1", "TEMP": dir,
			"REIMS_VGPU_CLOSE_REQUEST_PATH": filepath.Join(dir, "close-request"),
		} {
			if got := os.Getenv(key); got != want {
				t.Fatalf("%s = %q, want %q", key, got, want)
			}
		}
		pidfile := filepath.Join(dir, "custom.pid")
		sockets := []string{filepath.Join(dir, "qmp.sock"), filepath.Join(dir, "test,qmp.sock"), filepath.Join(dir, "reboot.sock")}
		for _, path := range append(sockets, pidfile) {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stale file %q was not removed: %v", path, err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "serial", "serial.log"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Println("fake QEMU started")
		pid := strconv.Itoa(os.Getpid())
		if mode == "cancel startup" || mode == "pidfile timeout" {
			pid = "not ready"
			for _, socket := range sockets {
				if err := os.WriteFile(socket, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := os.WriteFile(pidfile, []byte(pid), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "starting"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				fmt.Println("fake QEMU finished")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for test to release QEMU")
	}

	log, err := os.OpenFile(filepath.Join(dir, "commands"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := fmt.Fprintln(log, args[0])
	if err := errors.Join(writeErr, log.Close()); err != nil {
		t.Fatal(err)
	}
	switch args[0] {
	case "show":
		state := "stopped"
		if mode == "running" {
			state = "running, pid 123"
		}
		fmt.Printf("  state  %s\n  directory  %s\n", state, dir)
	case "command":
		quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
		fmt.Printf("unset REIMS_VGPU_WINDOW\nexport VK_DRIVER_FILES='new ICD'\nexec %s fake-qemu --pidfile %s -qmp %s --qmp %s --serial %s\n",
			quote(os.Args[0]), quote(filepath.Join(dir, "custom.pid")),
			quote("unix:"+escapeDonorOption(filepath.Join(dir, "test,qmp.sock"))+",server=on,wait=off"),
			quote("unix:"+filepath.Join(dir, "reboot.sock")+",server=on,wait=off"),
			quote("file:"+filepath.Join(dir, "serial", "serial.log")))
	case "start":
	default:
		t.Fatalf("unexpected ctl command %q", args)
	}
}

func TestBuildDonorSessionCommand(t *testing.T) {
	session := filepath.Join("D:/VM Builds", "Session, 1")
	vars := filepath.Join(session, "OVMF_VARS.fd")
	opts := DonorSessionOpts{
		SessionDir: session, TempOVMFVarsPath: vars, TargetDiskPath: `D:\VM Builds\Mac, 27.qcow2`,
		SSHHostPort: 22227, Headless: true,
	}
	exe, args, env, _, err := BuildDonorSessionCommand(strings.ReplaceAll(donorCommandScript, "\n", "\r\n"), opts)
	if err != nil {
		t.Fatal(err)
	}
	if exe != `C:\Program Files\reims\qemu-system-x86_64.exe` {
		t.Errorf("executable = %q", exe)
	}
	wantArgs := []string{
		"-name", "Rei's Tahoe VM",
		"-drive", `if=pflash,format=raw,readonly=on,file=D:\Donor VM\OVMF_CODE.fd`,
		"-drive", "if=pflash,format=raw,file=" + strings.ReplaceAll(vars, ",", ",,"),
		"-device", "ich9-ahci,id=sata,addr=0x2",
		"-drive", `id=opencore,if=none,format=qcow2,file=D:\Donor VM\opencore.qcow2,snapshot=on`,
		"-device", "ide-hd,bus=sata.2,drive=opencore",
		"-drive", `id=disk,if=none,format=qcow2,file=D:\Donor VM\disk,,main.qcow2,snapshot=on`,
		"-device", "ide-hd,bus=sata.3,drive=disk",
		"-netdev", "user,id=net0,ipv6=off,hostfwd=tcp:127.0.0.1:22227-:22",
		"-drive", "if=none,id=extra,file=data.qcow2,snapshot=on",
		"-drive", "if=none,id=read-only,file=read-only.img,readonly=on",
		"-pidfile", filepath.Join(session, "qemu.pid"),
		"-qmp", "unix:" + strings.ReplaceAll(filepath.Join(session, "qmp.sock"), ",", ",,") + ",server=on,wait=off",
		"-serial", "file:" + filepath.Join(session, "serial.log"),
		"-drive", `id=ggtarget,if=none,format=qcow2,file=D:\VM Builds\Mac,, 27.qcow2,snapshot=off`,
		"-device", "ide-hd,bus=sata.4,drive=ggtarget",
	}
	if !slices.Equal(args, wantArgs) {
		t.Errorf("arguments =\n%q\nwant\n%q", args, wantArgs)
	}
	wantEnv := map[string]string{"REIMS_VGPU_WINDOW": "0", "VK_DRIVER_FILES": `D:\GPU Drivers\icd.json`}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Errorf("environment = %v, want %v", env, wantEnv)
	}
}

func TestBuildDonorSessionCommandRawTarget(t *testing.T) {
	opts := DonorSessionOpts{
		SessionDir: "session", TempOVMFVarsPath: "session/OVMF_VARS.fd", TargetDiskPath: "target.img",
		TargetDiskFormat: "raw", SSHHostPort: 22227,
	}
	const forward = "hostfwd=tcp:127.0.0.1:22227-:22"
	script := strings.ReplaceAll(donorCommandScript, "hostfwd=tcp:127.0.0.1:8080-:80", forward)
	script = strings.ReplaceAll(script, "bus=sata.3", "bus=sata.0")
	script = strings.Replace(script, "\nexec ", "\nunset VK_DRIVER_FILES\nexec ", 1)
	_, args, env, unsetEnv, err := BuildDonorSessionCommand(script, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "id=ggtarget,if=none,format=raw,file=target.img,snapshot=off") ||
		!slices.Contains(args, "ide-hd,bus=sata.3,drive=ggtarget") ||
		!slices.Contains(args, "user,id=net0,ipv6=off,"+forward) || env["REIMS_VGPU_WINDOW"] != "1" {
		t.Errorf("raw target arguments = %q, environment = %v", args, env)
	}
	if got := ApplyEnvChanges([]string{"VK_DRIVER_FILES=old"}, env, unsetEnv); !slices.Equal(got, []string{"REIMS_VGPU_WINDOW=1"}) {
		t.Errorf("donor environment after unset = %q", got)
	}
	opts.SSHHostPort = 0
	_, args, _, _, err = BuildDonorSessionCommand(donorCommandScript, opts)
	if err != nil || !slices.Contains(args, "user,id=net0,ipv6=off") {
		t.Errorf("arguments without requested forwarding = %q, %v", args, err)
	}
}

func TestBuildDonorSessionCommandErrors(t *testing.T) {
	opts := DonorSessionOpts{
		SessionDir: "session", TempOVMFVarsPath: "session/OVMF_VARS.fd", TargetDiskPath: "target.qcow2", SSHHostPort: 22227,
	}
	for _, tc := range []struct {
		name   string
		script string
		want   string
	}{
		{"no exec", "#!/bin/sh\n# exec qemu\n", "missing exec"},
		{"empty exec", "exec ''", "missing executable"},
		{"bad quote", `exec "qemu`, "unterminated quote"},
		{"bad escape", `exec qemu \`, "unfinished escape"},
		{"drive without value", "exec qemu -drive -device", "missing value for -drive"},
		{"missing vars", strings.ReplaceAll(donorCommandScript, "OVMF_VARS.fd", "other.fd"), "OVMF_VARS.fd"},
		{"no network", strings.ReplaceAll(donorCommandScript, "user,id=net0", "tap,id=net0"), "user-mode net0"},
		{"installer attached", strings.ReplaceAll(donorCommandScript, "id=reimshelp,", "id=installer,"), "attached installer"},
		{"global snapshot", strings.TrimSpace(donorCommandScript) + " -snapshot\n", "global -snapshot"},
		{"double-dash snapshot", strings.TrimSpace(donorCommandScript) + " --snapshot\n", "global -snapshot"},
		{"no SATA port", strings.TrimSpace(donorCommandScript) + " -device ide-hd,bus=sata.0 -device ide-hd,bus=sata.1 -device ide-hd,bus=sata.4 -device ide-hd,bus=sata.5\n", "unused SATA port"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, args, env, _, err := BuildDonorSessionCommand(tc.script, opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) || exe != "" || args != nil || env != nil {
				t.Fatalf("result = %q, %q, %v, %v, want error containing %q", exe, args, env, err, tc.want)
			}
		})
	}
	for _, flag := range []string{"-hda", "-hdb", "-hdc", "-hdd", "-blockdev", "--blockdev", "-blockdev=driver=raw"} {
		t.Run(flag, func(t *testing.T) {
			script := strings.TrimSpace(donorCommandScript) + " " + flag + " extra.qcow2\n"
			exe, args, env, _, err := BuildDonorSessionCommand(script, opts)
			if err == nil || !strings.Contains(err.Error(), "cannot be isolated with a snapshot") || exe != "" || args != nil || env != nil {
				t.Fatalf("unsafe donor option %s: exe %q, args %q, env %v, err %v", flag, exe, args, env, err)
			}
		})
	}
	opts.TargetDiskPath = `D:\Donor VM\disk,main.qcow2`
	if _, _, _, _, err := BuildDonorSessionCommand(donorCommandScript, opts); err == nil || !strings.Contains(err.Error(), "must differ from donor drive") {
		t.Errorf("using donor disk as target: %v", err)
	}
	opts.TargetDiskPath = "target.qcow2"
	opts.TempOVMFVarsPath = `D:\Donor VM\OVMF_VARS.fd`
	if _, _, _, _, err := BuildDonorSessionCommand(donorCommandScript, opts); err == nil || !strings.Contains(err.Error(), "must differ from donor drive") {
		t.Errorf("using donor variables as the session copy: %v", err)
	}
}

func TestDonorQMPSocketPath(t *testing.T) {
	session := filepath.Join(t.TempDir(), strings.Repeat("长", 60))
	opts := DonorSessionOpts{SessionDir: session, TempOVMFVarsPath: filepath.Join(session, "OVMF_VARS.fd"), TargetDiskPath: "target.qcow2"}
	socket, err := DonorQMPSocketPath(session)
	if err != nil || len(socket) > 100 || filepath.Dir(socket) == session {
		t.Fatalf("short socket path = %q, %v", socket, err)
	}
	for _, path := range []string{"", "custom.sock", filepath.Join(session, "custom.sock")} {
		opts.QMPSocketPath = path
		_, args, _, _, err := BuildDonorSessionCommand(donorCommandScript, opts)
		expected := path
		if expected == "" || len(expected) > 100 {
			expected = socket
		}
		if err != nil || !slices.Contains(args, "unix:"+escapeDonorOption(expected)+",server=on,wait=off") {
			t.Fatalf("QMP arguments = %q, %v", args, err)
		}
	}
}
