package installer

import (
	"archive/tar"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
)

func buildSyntheticCPIO(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	writeEntry := func(name string, mode int, data []byte) {
		hdr := fmt.Sprintf("070707%06o%06o%06o%06o%06o%06o%06o%011o%06o%011o",
			0, 1, mode, 0, 0, 1, 0, 1700000000, len(name)+1, len(data))
		buf.WriteString(hdr)
		buf.WriteString(name)
		buf.WriteByte(0)
		buf.Write(data)
	}
	writeEntry("./Applications", 0o040755, nil)
	writeEntry("./Applications/Install macOS Tahoe.app", 0o040755, nil)
	writeEntry("./Applications/Install macOS Tahoe.app/Contents/Resources/startosinstall", 0o100755, []byte("#!/bin/sh\necho ok\n"))
	writeEntry("./Applications/Install macOS Tahoe.app/Contents/Latest", 0o120777, []byte("Resources/startosinstall"))
	writeEntry("TRAILER!!!", 0, nil)
	return buf.Bytes()
}

func buildSyntheticPBZX(t *testing.T, raw []byte) []byte {
	t.Helper()
	var xzBuf bytes.Buffer
	xw, err := xz.NewWriter(&xzBuf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := xw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := xw.Close(); err != nil {
		t.Fatal(err)
	}
	comp := xzBuf.Bytes()

	var out bytes.Buffer
	out.WriteString("pbzx")
	_ = binary.Write(&out, binary.BigEndian, uint64(0x1000000)) // flags
	_ = binary.Write(&out, binary.BigEndian, uint64(len(raw)))
	_ = binary.Write(&out, binary.BigEndian, uint64(len(comp)))
	out.Write(comp)
	return out.Bytes()
}

func buildSyntheticXAR(t *testing.T, payload []byte) []byte {
	t.Helper()
	tocXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<xar><toc><file id="1"><name>Payload</name><type>file</type><data><offset>0</offset><length>%d</length><size>%d</size></data></file></toc></xar>`,
		len(payload), len(payload))
	var tocComp bytes.Buffer
	zw := zlib.NewWriter(&tocComp)
	_, _ = zw.Write([]byte(tocXML))
	_ = zw.Close()

	var out bytes.Buffer
	var hdr [28]byte
	copy(hdr[0:4], "xar!")
	binary.BigEndian.PutUint16(hdr[4:6], 28)
	binary.BigEndian.PutUint16(hdr[6:8], 1)
	binary.BigEndian.PutUint64(hdr[8:16], uint64(tocComp.Len()))
	binary.BigEndian.PutUint64(hdr[16:24], uint64(len(tocXML)))
	binary.BigEndian.PutUint32(hdr[24:28], 1)
	out.Write(hdr[:])
	out.Write(tocComp.Bytes())
	out.Write(payload)
	return out.Bytes()
}

func TestEnsureOfflineHelperImageRoundTrip(t *testing.T) {
	cpio := buildSyntheticCPIO(t)
	pbzx := buildSyntheticPBZX(t, cpio)
	pkg := buildSyntheticXAR(t, pbzx)

	tmp := t.TempDir()
	offlineImg := filepath.Join(tmp, "macOS-Tahoe-26.7.3-25G342-offline-installer.img")
	err := BuildHFSPlusDiskImage(offlineImg, "Installer", []HFSFile{
		{
			Name: "InstallAssistant.pkg",
			Mode: 0o100644,
			Size: int64(len(pkg)),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(pkg)), nil },
		},
		{
			Name: "install-macos.sh",
			Mode: 0o100755,
			Size: int64(len("#!/bin/sh\n")),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("#!/bin/sh\n")), nil },
		},
	})
	if err != nil {
		t.Fatalf("BuildHFSPlusDiskImage(offline): %v", err)
	}

	cacheDir := filepath.Join(tmp, "cache")
	helperPath, err := EnsureOfflineHelperImage(cacheDir, offlineImg, 137438953472)
	if err != nil {
		t.Fatalf("EnsureOfflineHelperImage: %v", err)
	}

	// Second call must hit cache cleanly.
	helperPath2, err := EnsureOfflineHelperImage(cacheDir, offlineImg, 137438953472)
	if err != nil || helperPath2 != helperPath {
		t.Fatalf("cache reuse mismatch: %q vs %q (err=%v)", helperPath2, helperPath, err)
	}

	manualPath, err := EnsureOfflineHelperImage(cacheDir, offlineImg, 0)
	if err != nil || manualPath == helperPath {
		t.Fatalf("unverified disk reused blank-disk helper: %q (err=%v)", manualPath, err)
	}

	// Verify both install.sh and InstallApp.tar inside generated REIMSHELP HFS+ image.
	hf, err := os.Open(helperPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hf.Close()

	shOff, shSize, err := FindFileInHFSPlusImage(hf, "install.sh")
	if err != nil || shSize == 0 {
		t.Fatalf("install.sh not found in helper image: err=%v size=%d", err, shSize)
	}
	shBytes := make([]byte, shSize)
	if _, err := hf.ReadAt(shBytes, shOff); err != nil {
		t.Fatal(err)
	}
	shText := string(shBytes)
	for _, want := range []string{
		"BLANK_BYTES=137438953472",
		`tar -xf "$archive"`,
		"can_write()",
		"is_reserved_vol()",
		"diskutil list physical",
		`diskutil eraseDisk APFS "Macintosh HD" GPT`,
		"Refusing to erase a non-blank disk non-interactively.",
		"--erase",
	} {
		if !strings.Contains(shText, want) {
			t.Fatalf("install.sh missing expected fragment %q", want)
		}
	}

	tarOff, tarSize, err := FindFileInHFSPlusImage(hf, "InstallApp.tar")
	if err != nil || tarSize == 0 {
		t.Fatalf("InstallApp.tar not found in helper image: err=%v size=%d", err, tarSize)
	}
	tr := tar.NewReader(io.NewSectionReader(hf, tarOff, tarSize))
	foundBin := false
	foundSym := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read tar entry: %v", err)
		}
		if hdr.Name == "Applications/Install macOS Tahoe.app/Contents/Resources/startosinstall" {
			foundBin = true
			if hdr.Mode&0o111 == 0 {
				t.Errorf("startosinstall lost execute bit: mode=%o", hdr.Mode)
			}
		}
		if hdr.Name == "Applications/Install macOS Tahoe.app/Contents/Latest" {
			foundSym = true
			if hdr.Typeflag != tar.TypeSymlink || hdr.Linkname != "Resources/startosinstall" {
				t.Errorf("symlink mismatch: type=%v link=%q", hdr.Typeflag, hdr.Linkname)
			}
		}
	}
	if !foundBin || !foundSym {
		t.Fatalf("expected both binary and symlink in InstallApp.tar (bin=%v sym=%v)", foundBin, foundSym)
	}
}

func findPOSIXSh() string {
	if p, err := exec.LookPath("sh"); err == nil {
		return p
	}
	for _, cand := range []string{
		`C:\Program Files\Git\bin\sh.exe`,
		`C:\Program Files\Git\usr\bin\sh.exe`,
		`D:\DevTools\msys64\usr\bin\sh.exe`,
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return ""
}

func TestBlankExtentBytesRequiresCompleteMap(t *testing.T) {
	const blank = `[{"start":0,"length":4096,"depth":0,"present":false,"data":false,"zero":true}]`
	if got := blankExtentBytes([]byte(blank)); got != 4096 {
		t.Fatalf("valid map returned %d bytes", got)
	}
	for _, field := range []string{`"start":0`, `"length":4096`, `"depth":0`, `"present":false`, `"data":false`} {
		name, _, _ := strings.Cut(field, ":")
		for _, input := range []string{
			strings.Replace(blank, field+",", "", 1),
			strings.Replace(blank, field, name+":null", 1),
		} {
			if got := blankExtentBytes([]byte(input)); got != 0 {
				t.Errorf("incomplete map %s reported %d blank bytes", input, got)
			}
		}
	}
}

func TestBlankDiskBytes(t *testing.T) {
	qemu, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not on PATH")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(qemu, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("qemu-img %v: %v\n%s", args, err, out)
		}
	}
	run("create", "-f", "qcow2", "new.qcow2", "128G")
	run("create", "-f", "qcow2", "-b", "new.qcow2", "-F", "qcow2", "linked.qcow2")
	if err := os.WriteFile(filepath.Join(dir, "raw"), []byte("unpartitioned user data"), 0600); err != nil {
		t.Fatal(err)
	}
	run("convert", "-f", "raw", "-O", "qcow2", "raw", "used.qcow2")
	run("resize", "used.qcow2", "128G")
	for file, want := range map[string]uint64{"new.qcow2": 128 << 30, "linked.qcow2": 0, "used.qcow2": 0} {
		if got := BlankDiskBytes(t.Context(), qemu, nil, filepath.Join(dir, file)); got != want {
			t.Errorf("%s: got %d, want %d", file, got, want)
		}
	}
}

func TestHelperInstallScriptSyntaxAndDiskInspection(t *testing.T) {
	shBin := findPOSIXSh()
	if shBin == "" {
		t.Skip("POSIX sh not available")
	}
	tmp := t.TempDir()
	scriptPath := filepath.Join(tmp, "install.sh")
	script := string(HelperInstallScript())
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	lockPOSIXShell(t)
	// 1. POSIX sh syntax check.
	if out, err := exec.Command(shBin, "-n", scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("sh -n install.sh failed: %v\n%s", err, out)
	}

	// 2. Behavioral test of the disk-inspection helpers against realistic macOS
	//    Recovery diskutil output (blank VM disk + Installer + REIMSHELP +
	//    OPENCORE + Disk Image + non-blank partitioned disk).
	cut := strings.Index(script, "\nerase_mode=0")
	if cut < 0 {
		t.Fatal("could not locate erase_mode=0 boundary in install.sh")
	}
	stub := script[:cut] + `
diskutil() {
    case "$1 $2" in
        "list physical")
            if [ -n "$SCENARIO" ]; then
                echo "/dev/disk0 (internal, physical):"
                [ "$SCENARIO" != enumeration ] || return 1
                return 0
            fi
            cat <<'EOF'
/dev/disk0 (internal, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:                                                   *137.4 GB   disk0

/dev/disk1 (internal, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:      GUID_partition_scheme                        *19.8 GB    disk1
   1:                  Apple_HFS Installer               19.8 GB    disk1s1

/dev/disk2 (external, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:      GUID_partition_scheme                        *134.2 MB   disk2
   1:                  Apple_HFS REIMSHELP               134.2 MB   disk2s1

/dev/disk3 (internal, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:      GUID_partition_scheme                        *134.2 MB   disk3
   1:                        EFI OPENCORE                134.2 MB   disk3s1

/dev/disk4 (disk image):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:      GUID_partition_scheme                        +2.1 GB     disk4

/dev/disk5 (internal, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:      GUID_partition_scheme                        *137.4 GB   disk5
   1:                        EFI EFI                     209.7 MB   disk5s1
   2:                 Apple_APFS Container disk6         137.2 GB   disk5s2

/dev/disk7 (internal, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
   0:      GUID_partition_scheme                        *64.0 GB    disk7
   1:                  Apple_HFS Installer               64.0 GB    disk7s1
EOF
            ;;
        "info /dev/disk0")
            cat <<'EOF'
   Device Identifier:         disk0
   Whole:                     Yes
   Device / Media Name:       QEMU HARDDISK
   Virtual:                   No
   Protocol:                  SATA
   Media Read-Only:           No
   Disk Size:                 137.4 GB (137438953472 Bytes) (exactly 268435456 512-Byte-Units)
EOF
            case "$SCENARIO" in
                "empty content"*) echo "   Content (IOContent):" ;;
                "missing content") ;;
                "unknown content") echo "   Content (IOContent):       Unknown" ;;
                *) echo "   Content (IOContent):       None" ;;
            esac
            ;;
        "list /dev/disk0")
            [ "$SCENARIO" != list ] || return 1
            if [ "$SCENARIO" = short ]; then
                echo "/dev/disk0 (internal, physical):"
                return 0
            fi
            cat <<'EOF'
/dev/disk0 (internal, physical):
   #:                       TYPE NAME                    SIZE       IDENTIFIER
EOF
            case "$SCENARIO" in
                "empty content wrong disk") echo "   0: *137.4 GB disk1" ;;
                "empty content with partition")
                    echo "   0: *137.4 GB disk0"
                    echo "   1: Apple_HFS Data 137.4 GB disk0s1"
                    ;;
                *) echo "   0: *137.4 GB disk0" ;;
            esac
            ;;
        "info /dev/disk1")
            cat <<'EOF'
   Whole:                     Yes
   Virtual:                   No
   Protocol:                  SATA
   Read-Only Media:           No
   Content (IOContent):       GUID_partition_scheme
   Disk Size:                 19.8 GB (19800000000 Bytes)
EOF
            ;;
        "list /dev/disk1")
            cat <<'EOF'
   0:      GUID_partition_scheme                        *19.8 GB    disk1
   1:                  Apple_HFS Installer               19.8 GB    disk1s1
EOF
            ;;
        "info /dev/disk2")
            cat <<'EOF'
   Whole:                     Yes
   Virtual:                   No
   Protocol:                  USB
   Read-Only Media:           Yes
   Content (IOContent):       GUID_partition_scheme
   Disk Size:                 134.2 MB (134217728 Bytes)
EOF
            ;;
        "list /dev/disk2")
            cat <<'EOF'
   0:      GUID_partition_scheme                        *134.2 MB   disk2
   1:                  Apple_HFS REIMSHELP               134.2 MB   disk2s1
EOF
            ;;
        "info /dev/disk3")
            cat <<'EOF'
   Whole:                     Yes
   Virtual:                   No
   Protocol:                  SATA
   Read-Only Media:           No
   Content (IOContent):       GUID_partition_scheme
   Disk Size:                 134.2 MB (134217728 Bytes)
EOF
            ;;
        "list /dev/disk3")
            cat <<'EOF'
   0:      GUID_partition_scheme                        *134.2 MB   disk3
   1:                        EFI OPENCORE                134.2 MB   disk3s1
EOF
            ;;
        "info /dev/disk5")
            cat <<'EOF'
   Device Identifier:         disk5
   Whole:                     Yes
   Device / Media Name:       QEMU HARDDISK
   Virtual:                   No
   Protocol:                  SATA
   Read-Only Media:           No
   Content (IOContent):       GUID_partition_scheme
   Disk Size:                 137.4 GB (137438953472 Bytes)
EOF
            ;;
        "list /dev/disk5")
            cat <<'EOF'
/dev/disk5 (internal, physical):
   0:      GUID_partition_scheme                        *137.4 GB   disk5
   1:                        EFI EFI                     209.7 MB   disk5s1
   2:                 Apple_APFS Container disk6         137.2 GB   disk5s2
EOF
            ;;
        "info /dev/disk7")
            cat <<'EOF'
   Device Identifier:         disk7
   Whole:                     Yes
   Virtual:                   No
   Protocol:                  SATA
   Read-Only Media:           No
   Content (IOContent):       GUID_partition_scheme
   Disk Size:                 64.0 GB (64000000000 Bytes)
EOF
            ;;
        "list /dev/disk7")
            cat <<'EOF'
   0:      GUID_partition_scheme                        *64.0 GB    disk7
   1:                  Apple_HFS Installer               64.0 GB    disk7s1
EOF
            ;;
        "eraseDisk APFS") echo "ERASE $5"; exit 0 ;;
        *) return 1 ;;
    esac
}
`
	harness := stub + `
echo "MB1=$(bytes_to_mb 137438953472)"
echo "MB2=$(bytes_to_mb 500000)"
echo "MB3=$(bytes_to_mb invalid)"
for d in $(list_physical_disks); do
    inspect_candidate_disk "$d"
    echo "DISK=$d ok=$cand_ok blank=$cand_blank size=$cand_size_human reason=$cand_reason"
done
`
	harnessPath := filepath.Join(tmp, "harness.sh")
	if err := os.WriteFile(harnessPath, []byte(harness), 0o755); err != nil {
		t.Fatal(err)
	}
	outBytes, err := exec.Command(shBin, harnessPath).CombinedOutput()
	if err != nil {
		t.Fatalf("harness failed: %v\n%s", err, outBytes)
	}
	out := string(outBytes)
	for _, want := range []string{
		"MB1=137438",
		"MB2=0",
		"MB3=0",
		"DISK=/dev/disk0 ok=1 blank=1 size=137.4 GB reason=",
		"DISK=/dev/disk1 ok=0 blank=0 size=19.8 GB reason=too small",
		"DISK=/dev/disk2 ok=0 blank=0 size= reason=read-only media",
		"DISK=/dev/disk3 ok=0 blank=0 size=134.2 MB reason=too small",
		"DISK=/dev/disk5 ok=1 blank=0 size=137.4 GB reason=",
		"DISK=/dev/disk7 ok=0 blank=0 size=64.0 GB reason=contains reserved/installer volume",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing expected output line %q\nfull output:\n%s", want, out)
		}
	}
	if strings.Contains(out, "DISK=/dev/disk4") {
		t.Errorf("disk image /dev/disk4 should have been filtered out by list_physical_disks\nfull output:\n%s", out)
	}

	// Run the real selection and erase branches in an isolated volume tree.
	// The stub exits as soon as the script attempts a format.
	isolated := strings.ReplaceAll(stub+script[cut:], "/Volumes", "./Volumes")
	for _, dir := range []string{"Installer", "REIMSHELP"} {
		if err := os.MkdirAll(filepath.Join(tmp, "Volumes", dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, "Volumes", "Installer", "InstallAssistant.pkg"), []byte("pkg"), 0600); err != nil {
		t.Fatal(err)
	}
	writeInstaller := func(payload string) {
		t.Helper()
		var archive bytes.Buffer
		tw := tar.NewWriter(&archive)
		if err := tw.WriteHeader(&tar.Header{
			Name: "Applications/Install macOS Tahoe.app/Contents/Resources/startosinstall",
			Mode: 0755, Size: int64(len(payload)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, payload); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "Volumes", "REIMSHELP", "InstallApp.tar"), archive.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const executable = "#!/bin/sh\necho INSTALLER_FROM_ARCHIVE\n"
	for _, tc := range []struct {
		name, path    string
		size          uint64
		manual, empty bool
		erase         bool
	}{
		{name: "blank", size: 128 << 30, erase: true},
		{name: "empty content", size: 128 << 30, erase: true},
		{name: "empty content wrong disk", size: 128 << 30},
		{name: "empty content with partition", size: 128 << 30},
		{name: "empty content unverified"},
		{name: "missing content", size: 128 << 30},
		{name: "unknown content", size: 128 << 30, manual: true},
		{name: "enumeration", size: 128 << 30},
		{name: "list", size: 128 << 30},
		{name: "short", size: 128 << 30},
		{name: "unverified"},
		{name: "size mismatch", size: 64 << 30},
		{name: "missing package", size: 128 << 30, path: "InstallAssistant.pkg"},
		{name: "manual without archive", manual: true, path: "InstallApp.tar"},
		{name: "explicit", manual: true, erase: true},
		{name: "empty installer", size: 128 << 30, empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.empty {
				writeInstaller("")
			} else {
				writeInstaller(executable)
			}
			testScript := strings.Replace(isolated, "BLANK_BYTES=0", fmt.Sprintf("BLANK_BYTES=%d", tc.size), 1)
			if tc.path != "" {
				testScript = strings.Replace(testScript, tc.path, "missing", 1)
			}
			if err := os.WriteFile(harnessPath, []byte(testScript), 0755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(shBin, harnessPath)
			if tc.manual {
				cmd.Args = append(cmd.Args, "--erase", "disk0")
			}
			cmd.Env = append(os.Environ(), "SCENARIO="+tc.name)
			cmd.Dir = tmp
			out, err := cmd.CombinedOutput()
			if tc.erase {
				if err != nil || !strings.Contains(string(out), "ERASE /dev/disk0") {
					t.Fatalf("expected erase of disk0, got %v\n%s", err, out)
				}
			} else if err == nil || strings.Contains(string(out), "ERASE ") ||
				(!strings.Contains(string(out), "Refusing to erase") && !strings.Contains(string(out), "Offline installer package not found")) {
				t.Fatalf("expected erase=%t, got %v\n%s", tc.erase, err, out)
			}
		})
	}
	t.Run("existing volume with an older installer", func(t *testing.T) {
		writeInstaller(executable)
		if err := os.MkdirAll(filepath.Join(tmp, "target", "Applications", "Install macOS Z.app"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(harnessPath, []byte(isolated), 0755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(shBin, harnessPath, "./target", "--no-provision")
		cmd.Dir = tmp
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "INSTALLER_FROM_ARCHIVE") {
			t.Fatalf("did not run the installer from this helper: %v\n%s", err, out)
		}
	})
	t.Run("only final startosinstall failure is fatal", func(t *testing.T) {
		for _, dir := range []string{"target", "Volumes/REIMSPROV"} {
			if err := os.MkdirAll(filepath.Join(tmp, dir), 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(tmp, "Volumes", "REIMSPROV", "provision.pkg"), []byte("pkg"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(harnessPath, []byte(isolated), 0755); err != nil {
			t.Fatal(err)
		}
		for _, exit := range []int{0, 9} {
			writeInstaller(fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *--installpackage*) exit 1 ;; esac\nexit %d\n", exit))
			cmd := exec.Command(shBin, harnessPath, "./target")
			cmd.Dir = tmp
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit ||
				!strings.Contains(string(out), "REIMS_INSTALLPKG_UNSUPPORTED") ||
				strings.Contains(string(out), "REIMS_STARTOSINSTALL_FAILED") != (exit != 0) {
				t.Fatalf("expected final exit %d, got %v\n%s", exit, err, out)
			}
		}
	})
}

func writeTestQCOW2Header(t *testing.T, path, backing string) {
	t.Helper()
	buf := make([]byte, 128)
	copy(buf[0:4], []byte{'Q', 'F', 'I', 0xfb})
	binary.BigEndian.PutUint32(buf[4:8], 3)
	if backing != "" {
		binary.BigEndian.PutUint64(buf[8:16], 64)
		binary.BigEndian.PutUint32(buf[16:20], uint32(len(backing)))
		copy(buf[64:], []byte(backing))
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBlankDiskVerifierFyRun(t *testing.T) {
	dir := t.TempDir()
	standalone := filepath.Join(dir, "blank.qcow2")
	writeTestQCOW2Header(t, standalone, "")
	linked := filepath.Join(dir, "linked.qcow2")
	writeTestQCOW2Header(t, linked, "base.qcow2")

	t.Run("blank standalone disk via fyrun img map succeeds", func(t *testing.T) {
		var gotArgs []string
		v := BlankDiskVerifier{
			FyRunExe: "fyrun.exe",
			runHidden: func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
				gotArgs = append([]string(nil), args...)
				return []byte(`[{"start":0,"length":137438953472,"depth":0,"present":false,"zero":true,"data":false}]`), nil
			},
		}
		if !v.IsBlankDisk(t.Context(), standalone) {
			t.Fatal("expected IsBlankDisk=true")
		}
		if !slices.Equal(gotArgs, []string{"img", "map", "--json", standalone}) {
			t.Fatalf("unexpected args: %q", gotArgs)
		}
		if got := v.BlankDiskBytes(t.Context(), standalone); got != 137438953472 {
			t.Fatalf("BlankDiskBytes = %d, want 137438953472", got)
		}
	})

	t.Run("non-blank extent fails closed", func(t *testing.T) {
		v := BlankDiskVerifier{
			FyRunExe: "fyrun.exe",
			runHidden: func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
				return []byte(`[{"start":0,"length":65536,"depth":0,"present":true,"zero":false,"data":true}]`), nil
			},
		}
		if v.IsBlankDisk(t.Context(), standalone) {
			t.Fatal("expected IsBlankDisk=false for non-blank disk")
		}
		if got := v.BlankDiskBytes(t.Context(), standalone); got != 0 {
			t.Fatalf("BlankDiskBytes = %d, want 0", got)
		}
	})

	t.Run("missing fields or map error fails closed", func(t *testing.T) {
		vMissing := BlankDiskVerifier{
			FyRunExe: "fyrun.exe",
			runHidden: func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
				return []byte(`[{"start":0,"length":65536,"zero":true}]`), nil
			},
		}
		if vMissing.IsBlankDisk(t.Context(), standalone) || vMissing.BlankDiskBytes(t.Context(), standalone) != 0 {
			t.Fatal("incomplete map fields must fail closed")
		}

		vErr := BlankDiskVerifier{
			FyRunExe: "fyrun.exe",
			runHidden: func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
				return []byte("map failed"), errors.New("exit status 1")
			},
		}
		if vErr.IsBlankDisk(t.Context(), standalone) || vErr.BlankDiskBytes(t.Context(), standalone) != 0 {
			t.Fatal("map error must fail closed")
		}
	})

	t.Run("callback mode supports injected IsBlankDisk and fails closed on errors", func(t *testing.T) {
		vOK := BlankDiskVerifier{
			CheckBlank:  func(_ context.Context, _ string) (bool, error) { return true, nil },
			InspectSize: func(_ context.Context, _ string) (uint64, error) { return 64 << 30, nil },
		}
		if !vOK.IsBlankDisk(t.Context(), standalone) {
			t.Fatal("expected IsBlankDisk=true via callback")
		}
		if got := vOK.BlankDiskBytes(t.Context(), standalone); got != 64<<30 {
			t.Fatalf("BlankDiskBytes = %d, want %d", got, uint64(64<<30))
		}

		vErr := BlankDiskVerifier{
			CheckBlank:  func(_ context.Context, _ string) (bool, error) { return true, errors.New("boom") },
			InspectSize: func(_ context.Context, _ string) (uint64, error) { return 64 << 30, nil },
		}
		if vErr.IsBlankDisk(t.Context(), standalone) || vErr.BlankDiskBytes(t.Context(), standalone) != 0 {
			t.Fatal("callback error must fail closed")
		}

		vSizeErr := BlankDiskVerifier{
			CheckBlank:  func(_ context.Context, _ string) (bool, error) { return true, nil },
			InspectSize: func(_ context.Context, _ string) (uint64, error) { return 0, errors.New("size failed") },
		}
		if got := vSizeErr.BlankDiskBytes(t.Context(), standalone); got != 0 {
			t.Fatalf("BlankDiskBytes = %d, want 0 on size error", got)
		}
	})

	t.Run("missing fyrun executable fails closed", func(t *testing.T) {
		if (BlankDiskVerifier{}).IsBlankDisk(t.Context(), standalone) {
			t.Fatal("empty FyRunExe must fail closed")
		}
		if got := (BlankDiskVerifier{}).BlankDiskBytes(t.Context(), standalone); got != 0 {
			t.Fatalf("empty FyRunExe BlankDiskBytes = %d, want 0", got)
		}
		missing := BlankDiskVerifier{FyRunExe: filepath.Join(dir, "no-such-fyrun.exe")}
		if missing.IsBlankDisk(t.Context(), standalone) || missing.BlankDiskBytes(t.Context(), standalone) != 0 {
			t.Fatal("non-existent FyRunExe must fail closed")
		}
	})

	t.Run("linked qcow2 and raw device fail closed without running map", func(t *testing.T) {
		called := 0
		v := BlankDiskVerifier{
			FyRunExe: "fyrun.exe",
			runHidden: func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
				called++
				return []byte(`[{"start":0,"length":65536,"depth":0,"present":false,"zero":true,"data":false}]`), nil
			},
		}
		for _, target := range []string{linked, `\\.\PhysicalDrive1`, ""} {
			if v.IsBlankDisk(t.Context(), target) || v.BlankDiskBytes(t.Context(), target) != 0 {
				t.Fatalf("expected fail-closed for %q", target)
			}
		}
		if called != 0 {
			t.Fatalf("map should not be called for linked/raw/empty disk, got %d calls", called)
		}
	})
}
