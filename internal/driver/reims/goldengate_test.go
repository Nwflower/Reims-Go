package reims

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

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

func TestBuildDonorSessionCommand(t *testing.T) {
	session := filepath.Join("D:/VM Builds", "Session, 1")
	vars := filepath.Join(session, "OVMF_VARS.fd")
	opts := DonorSessionOpts{
		SessionDir: session, TempOVMFVarsPath: vars, TargetDiskPath: `D:\VM Builds\Mac, 27.qcow2`,
		SSHHostPort: 22227, Headless: true,
	}
	exe, args, env, err := BuildDonorSessionCommand(strings.ReplaceAll(donorCommandScript, "\n", "\r\n"), opts)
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
	_, args, env, err := BuildDonorSessionCommand(script, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(args, "id=ggtarget,if=none,format=raw,file=target.img,snapshot=off") ||
		!slices.Contains(args, "ide-hd,bus=sata.3,drive=ggtarget") ||
		!slices.Contains(args, "user,id=net0,ipv6=off,"+forward) || env["REIMS_VGPU_WINDOW"] != "1" {
		t.Errorf("raw target arguments = %q, environment = %v", args, env)
	}
	opts.SSHHostPort = 0
	_, args, _, err = BuildDonorSessionCommand(donorCommandScript, opts)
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
			exe, args, env, err := BuildDonorSessionCommand(tc.script, opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) || exe != "" || args != nil || env != nil {
				t.Fatalf("result = %q, %q, %v, %v, want error containing %q", exe, args, env, err, tc.want)
			}
		})
	}
	for _, flag := range []string{"-hda", "-hdb", "-hdc", "-hdd", "-blockdev", "--blockdev", "-blockdev=driver=raw"} {
		t.Run(flag, func(t *testing.T) {
			script := strings.TrimSpace(donorCommandScript) + " " + flag + " extra.qcow2\n"
			exe, args, env, err := BuildDonorSessionCommand(script, opts)
			if err == nil || !strings.Contains(err.Error(), "cannot be isolated with a snapshot") || exe != "" || args != nil || env != nil {
				t.Fatalf("unsafe donor option %s: exe %q, args %q, env %v, err %v", flag, exe, args, env, err)
			}
		})
	}
	opts.TargetDiskPath = `D:\Donor VM\disk,main.qcow2`
	if _, _, _, err := BuildDonorSessionCommand(donorCommandScript, opts); err == nil || !strings.Contains(err.Error(), "must differ from donor drive") {
		t.Errorf("using donor disk as target: %v", err)
	}
	opts.TargetDiskPath = "target.qcow2"
	opts.TempOVMFVarsPath = `D:\Donor VM\OVMF_VARS.fd`
	if _, _, _, err := BuildDonorSessionCommand(donorCommandScript, opts); err == nil || !strings.Contains(err.Error(), "must differ from donor drive") {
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
		_, args, _, err := BuildDonorSessionCommand(donorCommandScript, opts)
		expected := path
		if expected == "" || len(expected) > 100 {
			expected = socket
		}
		if err != nil || !slices.Contains(args, "unix:"+escapeDonorOption(expected)+",server=on,wait=off") {
			t.Fatalf("QMP arguments = %q, %v", args, err)
		}
	}
}
