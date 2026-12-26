package reims

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestBuildDeleteArgs(t *testing.T) {
	got := BuildDeleteArgs("macos-tahoe", false)
	want := []string{"delete", "--yes", "macos-tahoe"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BuildDeleteArgs(keepFiles=false) = %v, want %v", got, want)
	}
	gotKeep := BuildDeleteArgs("macos-tahoe", true)
	wantKeep := []string{"delete", "--yes", "macos-tahoe", "--keep-files"}
	if !reflect.DeepEqual(gotKeep, wantKeep) {
		t.Fatalf("BuildDeleteArgs(keepFiles=true) = %v, want %v", gotKeep, wantKeep)
	}
}

func TestCleanAbortedCreateDir(t *testing.T) {
	dataDir := t.TempDir()
	vmDir := filepath.Join(dataDir, "reims-ctl", "vms", "macos-tahoe")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, creatingMarker), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "disk.qcow2"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Refuses if VM is registered.
	removed, err := CleanAbortedCreateDir(dataDir, CreateOpts{Name: "macos-tahoe"}, []VMListItem{{Name: "macos-tahoe"}})
	if err != nil || removed != "" {
		t.Fatalf("expected skip for registered VM, got removed=%q err=%v", removed, err)
	}

	// Refuses if vm.toml exists.
	tomlPath := filepath.Join(vmDir, "vm.toml")
	if err := os.WriteFile(tomlPath, []byte("cpus = 8\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err = CleanAbortedCreateDir(dataDir, CreateOpts{Name: "macos-tahoe"}, nil)
	if err != nil || removed != "" {
		t.Fatalf("expected skip when vm.toml exists, got removed=%q err=%v", removed, err)
	}
	_ = os.Remove(tomlPath)

	// Cleans when unregistered, .reims-ctl-creating exists, and vm.toml is absent.
	removed, err = CleanAbortedCreateDir(dataDir, CreateOpts{Name: "macos-tahoe"}, nil)
	if err != nil || removed != vmDir {
		t.Fatalf("expected removal of %q, got removed=%q err=%v", vmDir, removed, err)
	}
	if _, err := os.Stat(vmDir); !os.IsNotExist(err) {
		t.Fatalf("expected %q to be deleted, stat err=%v", vmDir, err)
	}

	// Refuses arbitrary non-empty directory without marker.
	customDir := filepath.Join(t.TempDir(), "user-folder")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "notes.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err = CleanAbortedCreateDir(dataDir, CreateOpts{Name: "other", Dir: customDir}, nil)
	if err != nil || removed != "" {
		t.Fatalf("expected skip without marker, got removed=%q err=%v", removed, err)
	}
}

func TestAbortedCreatePreservesRegisteredVMInTarget(t *testing.T) {
	target := filepath.Join(t.TempDir(), "unfinished")
	child := filepath.Join(target, "existing")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(target, creatingMarker), filepath.Join(child, "vm.toml")} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts := CreateOpts{Name: "new-vm", Dir: target}
	registered := []VMListItem{{Name: "existing", Dir: child}}
	if removed, err := CleanAbortedCreateDir("", opts, registered); err != nil || removed != "" {
		t.Fatalf("cleanup = %q, %v, want registered VM preserved", removed, err)
	}
	if issue := ValidateCreateTargetDir("", opts, registered, i18n.EnUS); issue == nil || issue.Code != "dir_not_empty" {
		t.Fatalf("validation = %+v, want directory conflict", issue)
	}

	// Symmetric protection: a subdirectory inside a registered VM's folder must not be cleaned either.
	nested := filepath.Join(child, "unfinished")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, creatingMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nestedOpts := CreateOpts{Name: "nested-vm", Dir: nested}
	if removed, err := CleanAbortedCreateDir("", nestedOpts, registered); err != nil || removed != "" {
		t.Fatalf("nested cleanup = %q, %v, want registered VM subtree preserved", removed, err)
	}
	if issue := ValidateCreateTargetDir("", nestedOpts, registered, i18n.EnUS); issue == nil || issue.Code != "dir_not_empty" {
		t.Fatalf("nested validation = %+v, want directory conflict", issue)
	}
}

func TestWHPXNestedVirtCompat(t *testing.T) {
	sampleErr := "2026-11-28T13:04:47Z qemu: -accel whpx: WHPX: Failed to enable nested virtualization, hr=80370302\n"
	if !IsWHPXNestedVirtError(sampleErr) {
		t.Fatalf("expected IsWHPXNestedVirtError to match")
	}
	if IsWHPXNestedVirtError("some unrelated error") {
		t.Fatalf("unexpected match on unrelated error")
	}
	for _, benign := range []string{
		"2026-12-13T09:21:10.050439Z qemu-system-x86_64.exe: -accel whpx: warning: WHPX: Failed to enable nested virtualization, hr=80370302: going on without it\r\nqemu: some unrelated start failure\n",
		"qemu-system-x86_64.exe: -accel whpx: warning: WHPX: Failed to enable nested virtualization, hr=80370302; continuing without nested virt\n",
	} {
		if IsWHPXNestedVirtError(benign) {
			t.Fatalf("non-fatal WHPX nested-virt advisory must not match IsWHPXNestedVirtError: %q", benign)
		}
	}

	if got := MergeKernelIrqchipOffArgs(""); got != "-machine kernel-irqchip=off" {
		t.Fatalf("MergeKernelIrqchipOffArgs(empty) = %q", got)
	}
	existing := "-no-reboot -qmp tcp:127.0.0.1:45555,server=on,wait=off"
	want := existing + " -machine kernel-irqchip=off"
	if got := MergeKernelIrqchipOffArgs(existing); got != want {
		t.Fatalf("MergeKernelIrqchipOffArgs = %q, want %q", got, want)
	}
	// Idempotent when already set.
	if got := MergeKernelIrqchipOffArgs(want); got != want {
		t.Fatalf("expected idempotent merge, got %q", got)
	}
	if !HasKernelIrqchipArg("-accel whpx,kernel-irqchip=on") {
		t.Fatalf("expected HasKernelIrqchipArg to detect accel form")
	}
}

func TestIsWHPXNoAcceleratorError(t *testing.T) {
	sample := "2026-11-29T18:01:40.594876Z qemu-system-x86_64.exe: -accel whpx: WHPX: No accelerator found, hr=00000000\n" +
		"2026-11-29T18:01:40.596903Z qemu-system-x86_64.exe: -accel whpx: failed to initialize whpx: No space left on device\n"
	if !IsWHPXNoAcceleratorError(sample) {
		t.Fatalf("expected IsWHPXNoAcceleratorError to match WHPX ENOSPC output")
	}
	if !IsWHPXNoAcceleratorError("qemu: -accel whpx: failed to initialize whpx: No space left on device") {
		t.Fatalf("expected IsWHPXNoAcceleratorError to match ENOSPC line alone")
	}
	if IsWHPXNoAcceleratorError("write disk.qcow2: No space left on device") {
		t.Fatalf("must not misclassify genuine disk-full error as WHPX error")
	}
}

func TestMergeAndStripOfflineHelperArgs(t *testing.T) {
	base := `-no-reboot -qmp tcp:127.0.0.1:45555,server=on,wait=off -machine kernel-irqchip=off`
	merged := MergeOfflineHelperArgs(base, `D:\Data\reims-go\cache\reims-helper.img`)
	if !strings.Contains(merged, "id=reimshelp,if=none,format=raw,readonly=on,file=D:/Data/reims-go/cache/reims-helper.img") {
		t.Fatalf("unexpected merged helper args: %q", merged)
	}
	merged2 := MergeOfflineHelperArgs(merged, `D:\My Data\helper,v2.img`)
	if strings.Count(merged2, "id=reimshelp,") != 1 || !strings.Contains(merged2, "helper,,v2.img") {
		t.Fatalf("expected idempotent replace with comma escape: %q", merged2)
	}
	stripped := StripOfflineHelperArgs(merged2)
	if stripped != base {
		t.Fatalf("StripOfflineHelperArgs = %q, want %q", stripped, base)
	}
}

func TestBuildUpdateOpenCoreArgs(t *testing.T) {
	gotOn := strings.Join(BuildUpdateOpenCoreArgs("macos-tahoe", true), " ")
	if gotOn != "update-opencore macos-tahoe --boot-selection=true" {
		t.Fatalf("BuildUpdateOpenCoreArgs(true) = %q", gotOn)
	}
	gotOff := strings.Join(BuildUpdateOpenCoreArgs("macos-tahoe", false), " ")
	if gotOff != "update-opencore macos-tahoe --boot-selection=false" {
		t.Fatalf("BuildUpdateOpenCoreArgs(false) = %q", gotOff)
	}
}

func TestCreateDefaultNVMeAndPreview(t *testing.T) {
	opts := CreateOpts{Name: "macos-tahoe", MacOS: "tahoe", CPUs: 8, Memory: "16G"}
	if got := EffectiveCreateDiskController(opts); got != "nvme" {
		t.Fatalf("EffectiveCreateDiskController default = %q, want nvme", got)
	}
	if EffectiveCreateCapture(opts) {
		t.Fatalf("EffectiveCreateCapture default = true, want false")
	}
	cmd, err := PreviewCreateCommandWithCapture(opts, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd, "&& reims-ctl set macos-tahoe --disk-controller nvme --capture false") {
		t.Fatalf("PreviewCreateCommand missing nvme + capture=false set step: %q", cmd)
	}
	opts.DiskController = "ahci"
	on := true
	opts.Capture = &on
	cmdAhciCaptureOn, err := PreviewCreateCommandWithCapture(opts, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cmdAhciCaptureOn, "&& reims-ctl set") {
		t.Fatalf("PreviewCreateCommand should omit set step for ahci + capture=true: %q", cmdAhciCaptureOn)
	}
}

func TestPostCreateSetOptsAndPreviewWithCapture(t *testing.T) {
	for _, tc := range []struct {
		name, controller, wantSet string
		supported                 bool
	}{
		{name: "legacy NVMe", controller: "nvme", supported: true, wantSet: "set test --disk-controller nvme --capture false"},
		{name: "modern NVMe", controller: "nvme", wantSet: "set test --disk-controller nvme"},
		{name: "legacy AHCI", controller: "ahci", supported: true, wantSet: "set test --capture false"},
		{name: "modern AHCI", controller: "ahci"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := CreateOpts{Name: "test", MacOS: "tahoe", DiskController: tc.controller}
			postSet, ok := PostCreateSetOptsWithCapture(opts, tc.supported)
			if ok != (tc.wantSet != "") {
				t.Fatalf("post-create set needed = %t, want %q", ok, tc.wantSet)
			}
			if ok {
				args, err := BuildSetArgs(postSet)
				if err != nil || strings.Join(args, " ") != tc.wantSet {
					t.Fatalf("post-create set = %q, err = %v, want %q", args, err, tc.wantSet)
				}
			}
			cmd, err := PreviewCreateCommandWithCapture(opts, tc.supported)
			_, set, _ := strings.Cut(cmd, " && reims-ctl ")
			if err != nil || set != tc.wantSet {
				t.Fatalf("preview = %q, err = %v, want set %q", cmd, err, tc.wantSet)
			}
		})
	}
}

func TestMergeAndStripGuestToolsArgs(t *testing.T) {
	base := `-drive id=reimshelp,if=none,format=raw,readonly=on,file=D:/help.img -device usb-storage,id=reimshelp-dev,drive=reimshelp,bus=xhci.0`
	merged := MergeGuestToolsArgs(base, `D:\Data\reims-go\cache\m0-tools.img`)
	if !HasGuestToolsArgs(merged) || !strings.Contains(merged, "id=reimshelp,") {
		t.Fatalf("expected both reimshelp and reimstools coexisting: %q", merged)
	}
	stripped := StripGuestToolsArgs(merged)
	if stripped != base || HasGuestToolsArgs(stripped) {
		t.Fatalf("StripGuestToolsArgs = %q, want %q", stripped, base)
	}
}

func TestCheckSuspendGuestTools(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "Guest Tools, mac.img")
	base := "-netdev user,id=reimstools-net,ipv6=off -device virtio-net-pci,id=reimstools-nic,netdev=reimstools-net"
	attached := MergeGuestToolsArgs(base, image)
	c := &Client{Locale: i18n.EnUS}
	for _, tt := range []struct {
		name, extra, live, wantErr string
	}{
		{"no disk", base, "", ""},
		{"attached", attached, image, ""},
		{"pending ejection", StripGuestToolsArgs(attached), image, "Cannot suspend"},
		{"pending attachment", attached, "", "Cannot suspend"},
		{"different disk", attached, filepath.Join(dir, "other.img"), "Cannot suspend"},
		{"relative path", MergeGuestToolsArgs(base, filepath.Base(image)), image, ""},
		{"missing device", "-drive id=reimstools,file=disk.img", "", "incomplete"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := c.CheckSuspendGuestTools(VMDetail{Directory: dir, ExtraArgs: tt.extra}, tt.live)
			if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("check Guest Tools disk = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestDiskImportAndCoWArgs(t *testing.T) {
	if !NeedsDiskConversion(`D:\vms\mac.vmdk`) || !NeedsDiskConversion(`D:\vms\mac.RAW`) {
		t.Fatalf("expected .vmdk and .raw to need conversion")
	}
	if NeedsDiskConversion(`D:\vms\disk.qcow2`) || NeedsDiskConversion(`D:\vms\disk.img`) {
		t.Fatalf("did not expect .qcow2/.img to need conversion")
	}
	wantOpts := DefaultQCOW2CreateOptions().OptionString()
	conv := strings.Join(BuildConvertToQCOW2Args("in.vmdk", "out.qcow2"), " ")
	if conv != "convert -O qcow2 -o "+wantOpts+" in.vmdk out.qcow2" {
		t.Fatalf("BuildConvertToQCOW2Args = %q", conv)
	}
	cow := strings.Join(BuildCoWOverlayArgs("golden.qcow2", "cow-dev.qcow2", DefaultQCOW2CreateOptions()), " ")
	if cow != "create -f qcow2 -b golden.qcow2 -F qcow2 -o "+wantOpts+" cow-dev.qcow2" {
		t.Fatalf("BuildCoWOverlayArgs = %q", cow)
	}
	cmp := strings.Join(BuildCompactDiskArgs("disk.qcow2", "disk.compact.tmp", DefaultQCOW2CreateOptions()), " ")
	if cmp != "convert -p -f qcow2 -O qcow2 -o "+wantOpts+" disk.qcow2 disk.compact.tmp" {
		t.Fatalf("BuildCompactDiskArgs = %q", cmp)
	}
}

func TestValidateCreateTargetDir(t *testing.T) {
	dataDir := t.TempDir()
	vmDir := filepath.Join(dataDir, "reims-ctl", "vms", "macos-tahoe2")

	// Missing directory is allowed.
	if issue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "macos-tahoe2"}, nil, i18n.EnUS); issue != nil {
		t.Fatalf("missing dir should be allowed, got %+v", issue)
	}

	// Empty directory is allowed.
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if issue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "macos-tahoe2"}, nil, i18n.EnUS); issue != nil {
		t.Fatalf("empty dir should be allowed, got %+v", issue)
	}

	// Unregistered aborted create dir (.reims-ctl-creating without vm.toml) is allowed
	// because CleanAbortedCreateDir removes it before create runs.
	marker := filepath.Join(vmDir, creatingMarker)
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if issue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "macos-tahoe2"}, nil, i18n.EnUS); issue != nil {
		t.Fatalf("aborted create dir should be allowed, got %+v", issue)
	}
	_ = os.Remove(marker)

	// Leftover non-empty directory (e.g. from --keep-files or failed delete) is rejected.
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte("name = \"macos-tahoe2\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	issueEn := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "macos-tahoe2"}, nil, i18n.EnUS)
	if issueEn == nil || issueEn.Field != "dir" || issueEn.Code != "dir_not_empty" || !strings.Contains(issueEn.Message, vmDir) {
		t.Fatalf("leftover default dir (en-US) = %+v", issueEn)
	}
	issueZh := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "macos-tahoe2"}, nil, i18n.ZhCN)
	if issueZh == nil || issueZh.Field != "dir" || issueZh.Code != "dir_not_empty" || !strings.Contains(issueZh.Message, vmDir) {
		t.Fatalf("leftover default dir (zh-CN) = %+v", issueZh)
	}

	// Suppress duplicate dir error on default dir when name itself is already registered.
	if issue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "macos-tahoe2"}, []VMListItem{{Name: "macos-tahoe2"}}, i18n.EnUS); issue != nil {
		t.Fatalf("registered VM default dir should defer to name_taken, got %+v", issue)
	}

	// Non-empty custom dir is rejected even if VM name differs or is registered.
	customDir := filepath.Join(t.TempDir(), "occupied")
	if err := os.MkdirAll(customDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "notes.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	customIssue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "fresh-vm", Dir: customDir}, nil, i18n.EnUS)
	if customIssue == nil || customIssue.Field != "dir" || customIssue.Code != "dir_not_empty" || !strings.Contains(customIssue.Message, customDir) {
		t.Fatalf("non-empty custom dir = %+v", customIssue)
	}

	// Regular file at target path is rejected as dir_not_directory.
	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileIssue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "fresh-vm", Dir: filePath}, nil, i18n.EnUS)
	if fileIssue == nil || fileIssue.Field != "dir" || fileIssue.Code != "dir_not_directory" {
		t.Fatalf("regular file target = %+v", fileIssue)
	}

	// Invalid VM name with empty Dir must not stat outside vms/.
	if issue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "../escape"}, nil, i18n.EnUS); issue != nil {
		t.Fatalf("invalid name should return nil target dir issue, got %+v", issue)
	}
}

func TestValidateCreateTargetDirInaccessible(t *testing.T) {
	dataDir := t.TempDir()
	vmDir := filepath.Join(dataDir, "reims-ctl", "vms", "locked-vm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	origStat := targetDirStat
	origRead := targetDirReadOne
	t.Cleanup(func() {
		targetDirStat = origStat
		targetDirReadOne = origRead
	})

	// Non-NotExist stat error (e.g., permission denied or NTFS delete-pending) must report dir_inaccessible.
	targetDirStat = func(string) (os.FileInfo, error) {
		return nil, os.ErrPermission
	}
	issueEn := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "locked-vm"}, nil, i18n.EnUS)
	if issueEn == nil || issueEn.Field != "dir" || issueEn.Code != "dir_inaccessible" || !strings.Contains(issueEn.Message, vmDir) {
		t.Fatalf("stat permission error (en-US) = %+v", issueEn)
	}
	issueZh := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "locked-vm"}, nil, i18n.ZhCN)
	if issueZh == nil || issueZh.Field != "dir" || issueZh.Code != "dir_inaccessible" || !strings.Contains(issueZh.Message, vmDir) {
		t.Fatalf("stat permission error (zh-CN) = %+v", issueZh)
	}

	// Non-NotExist ReadDir error must also report dir_inaccessible.
	targetDirStat = origStat
	targetDirReadOne = func(string) (bool, error) {
		return false, os.ErrPermission
	}
	issueRead := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "locked-vm"}, nil, i18n.EnUS)
	if issueRead == nil || issueRead.Field != "dir" || issueRead.Code != "dir_inaccessible" {
		t.Fatalf("readdir permission error = %+v", issueRead)
	}

	// If directory vanished between Stat and Open/ReadDir, allow it.
	targetDirReadOne = func(string) (bool, error) {
		return false, os.ErrNotExist
	}
	if issue := ValidateCreateTargetDir(dataDir, CreateOpts{Name: "locked-vm"}, nil, i18n.EnUS); issue != nil {
		t.Fatalf("vanished dir during readdir should be allowed, got %+v", issue)
	}
}
