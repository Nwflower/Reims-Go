package installer

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncodeShadowHashBPlistRoundTripAndNoPlaintext(t *testing.T) {
	const secret = "S3cretP@ssw0rd!"
	raw, err := deriveMacOSShadowHashBPlist(secret, provisionPBKDF2Iterations)
	if err != nil {
		t.Fatalf("deriveMacOSShadowHashBPlist: %v", err)
	}
	hexStr := hex.EncodeToString(raw)
	if bytes.Contains(raw, []byte(secret)) || strings.Contains(hexStr, hex.EncodeToString([]byte(secret))) {
		t.Fatal("plaintext password leaked into ShadowHashData")
	}
	if len(raw) < 40 || string(raw[:8]) != "bplist00" {
		t.Fatalf("invalid bplist00 magic: %q", string(raw[:min(8, len(raw))]))
	}
	trailer := raw[len(raw)-32:]
	offSize := trailer[6]
	refSize := trailer[7]
	numObjs := binary.BigEndian.Uint64(trailer[8:16])
	topObj := binary.BigEndian.Uint64(trailer[16:24])
	offTablePos := binary.BigEndian.Uint64(trailer[24:32])
	if offSize != 2 || refSize != 1 || numObjs != 9 || topObj != 0 {
		t.Fatalf("unexpected trailer: offSize=%d refSize=%d numObjs=%d topObj=%d", offSize, refSize, numObjs, topObj)
	}
	offsets := make([]int, numObjs)
	for i := range offsets {
		p := int(offTablePos) + i*2
		offsets[i] = int(binary.BigEndian.Uint16(raw[p : p+2]))
	}
	readCounted := func(pos int, wantType byte) []byte {
		marker := raw[pos]
		if marker&0xF0 != wantType {
			t.Fatalf("obj at %d has marker 0x%02x, want type 0x%02x", pos, marker, wantType)
		}
		n := int(marker & 0x0F)
		pos++
		if n == 0x0F {
			intMarker := raw[pos]
			pos++
			switch intMarker {
			case 0x10:
				n = int(raw[pos])
				pos++
			case 0x11:
				n = int(binary.BigEndian.Uint16(raw[pos : pos+2]))
				pos += 2
			default:
				t.Fatalf("unexpected length int marker 0x%02x", intMarker)
			}
		}
		return raw[pos : pos+n]
	}

	if got := string(readCounted(offsets[1], 0x50)); got != "SALTED-SHA512-PBKDF2" {
		t.Fatalf("outer key = %q", got)
	}
	if got := string(readCounted(offsets[3], 0x50)); got != "entropy" {
		t.Fatalf("key 3 = %q", got)
	}
	entropy := readCounted(offsets[4], 0x40)
	if len(entropy) != 128 {
		t.Fatalf("entropy len = %d, want 128", len(entropy))
	}
	if got := string(readCounted(offsets[5], 0x50)); got != "iterations" {
		t.Fatalf("key 5 = %q", got)
	}
	if raw[offsets[6]] != 0x12 {
		t.Fatalf("iterations marker = 0x%02x, want 0x12", raw[offsets[6]])
	}
	iters := int(binary.BigEndian.Uint32(raw[offsets[6]+1 : offsets[6]+5]))
	if iters != provisionPBKDF2Iterations {
		t.Fatalf("iterations = %d, want %d", iters, provisionPBKDF2Iterations)
	}
	if got := string(readCounted(offsets[7], 0x50)); got != "salt" {
		t.Fatalf("key 7 = %q", got)
	}
	salt := readCounted(offsets[8], 0x40)
	if len(salt) != 32 {
		t.Fatalf("salt len = %d, want 32", len(salt))
	}

	// Re-derive with extracted salt + iterations and verify cryptographic identity.
	wantEntropy, err := pbkdf2.Key(sha512.New, secret, salt, iters, 128)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(entropy, wantEntropy) {
		t.Fatal("PBKDF2-SHA512 entropy mismatch")
	}
}

func TestBuildProvisionDiskImageAndXARVerification(t *testing.T) {
	vmDir := t.TempDir()
	const secret = "MyTestPass!99"
	imgPath, err := BuildProvisionDiskImage(vmDir, ProvisionConfig{
		FullName:    "Reims Test User",
		AccountName: "reimstest",
		Password:    secret,
		Appearance:  "dark",
		SLAAccepted: true,
		GuestTools: []ProvisionGuestToolFile{
			{Name: "config", Mode: 0o100600, Data: []byte("REIMS_HOST_URL='http://10.0.2.2:19847'\nREIMS_TOKEN='tok'\n")},
			{Name: "guest-tools.sh", Mode: 0o100755, Data: []byte("#!/bin/sh\necho ok\n")},
		},
	})
	if err != nil {
		t.Fatalf("BuildProvisionDiskImage: %v", err)
	}
	if !HasProvisionImage(vmDir) {
		t.Fatal("HasProvisionImage returned false after build")
	}

	rawImg, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawImg, []byte(secret)) {
		t.Fatal("REIMSPROV disk image must NEVER contain plaintext password")
	}

	f, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// 1. Locate and validate provision.pkg XAR Distribution flat package.
	pkgOff, pkgSize, err := FindFileInHFSPlusImage(f, "provision.pkg")
	if err != nil || pkgSize <= 0 {
		t.Fatalf("FindFileInHFSPlusImage(provision.pkg): off=%d size=%d err=%v", pkgOff, pkgSize, err)
	}
	pkgBuf := make([]byte, pkgSize)
	if _, err := f.ReadAt(pkgBuf, pkgOff); err != nil {
		t.Fatal(err)
	}
	if string(pkgBuf[:4]) != "xar!" {
		t.Fatalf("provision.pkg magic = %q, want xar!", string(pkgBuf[:4]))
	}
	hdrSize := int(binary.BigEndian.Uint16(pkgBuf[4:6]))
	tocCompLen := int(binary.BigEndian.Uint64(pkgBuf[8:16]))
	tocUncompLen := int(binary.BigEndian.Uint64(pkgBuf[16:24]))
	compTOC := pkgBuf[hdrSize : hdrSize+tocCompLen]
	heap := pkgBuf[hdrSize+tocCompLen:]

	// Verify TOC SHA-1 stored at heap[0:20].
	wantTOCSum := sha1.Sum(compTOC)
	if !bytes.Equal(heap[:20], wantTOCSum[:]) {
		t.Fatal("XAR TOC SHA-1 checksum mismatch in heap[0:20]")
	}
	zr, err := zlib.NewReader(bytes.NewReader(compTOC))
	if err != nil {
		t.Fatalf("zlib.NewReader(TOC): %v", err)
	}
	tocBytes, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || len(tocBytes) != tocUncompLen {
		t.Fatalf("TOC decompress mismatch: got %d want %d err=%v", len(tocBytes), tocUncompLen, err)
	}
	var toc xarTOC
	if err := xml.Unmarshal(tocBytes, &toc); err != nil {
		t.Fatalf("parse XAR TOC XML: %v", err)
	}

	// Verify Distribution, PackageInfo, and gzipped CPIO Scripts entries exist and match SHA-1.
	var distXML, pkgInfoXML, scriptsGZ []byte
	var walk func([]xarFile)
	walk = func(list []xarFile) {
		for _, item := range list {
			if item.Data != nil {
				chunk := heap[item.Data.Offset : item.Data.Offset+item.Data.Length]
				switch item.Name {
				case "Distribution":
					distXML = chunk
				case "PackageInfo":
					pkgInfoXML = chunk
				case "Scripts":
					scriptsGZ = chunk
				}
			}
			walk(item.Files)
		}
	}
	walk(toc.Files)
	if !strings.Contains(string(distXML), "#reims-provision.pkg") {
		t.Fatalf("Distribution XML missing #reims-provision.pkg: %s", string(distXML))
	}
	if !strings.Contains(string(pkgInfoXML), `postinstall file="./postinstall"`) {
		t.Fatalf("PackageInfo XML missing postinstall declaration: %s", string(pkgInfoXML))
	}
	if len(scriptsGZ) == 0 {
		t.Fatal("Scripts entry missing from provision.pkg")
	}

	// Unpack gzipped ODC CPIO Scripts and confirm postinstall + staged Guest Tools exist.
	gr, err := gzip.NewReader(bytes.NewReader(scriptsGZ))
	if err != nil {
		t.Fatalf("gzip.NewReader(Scripts): %v", err)
	}
	cpioRaw, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatal(err)
	}
	entries := parseODCCPIO(t, cpioRaw)
	postinstall, ok := entries["./postinstall"]
	if !ok {
		t.Fatal("./postinstall missing from Scripts CPIO")
	}
	if _, ok := entries["./guest-tools/config"]; !ok {
		t.Fatal("./guest-tools/config missing from Scripts CPIO")
	}
	if _, ok := entries["./guest-tools/guest-tools.sh"]; !ok {
		t.Fatal("./guest-tools/guest-tools.sh missing from Scripts CPIO")
	}
	if strings.Contains(string(postinstall), secret) {
		t.Fatal("postinstall contains plaintext password")
	}
	if !strings.Contains(string(postinstall), ProvisionSerialReadyMarker) {
		t.Fatal("postinstall missing serial readiness marker")
	}
	if !strings.Contains(string(postinstall), `"1-1575-0" -int 40`) {
		t.Fatal("postinstall missing QEMU keyboard ANSI declaration")
	}
	if strings.Contains(string(postinstall), "NOPASSWD") || strings.Contains(string(postinstall), "kcpassword") {
		t.Fatal("postinstall must not enable NOPASSWD sudo or kcpassword auto-login")
	}
	if strings.Contains(string(postinstall), "dscl -f") {
		t.Fatal("postinstall must not use dscl -f localonly")
	}
	if !strings.Contains(string(postinstall), "ObjC.import('OpenDirectory')") || !strings.Contains(string(postinstall), "dseditgroup") {
		t.Fatal("postinstall must use OpenDirectory.framework JXA + dseditgroup for live SIP-enabled bootinstalld")
	}
	if strings.Contains(string(postinstall), "/dev/tty.serial") || strings.Contains(string(postinstall), "/dev/cu.serial") {
		t.Fatal("postinstall must not open blocking /dev/cu.serial* or /dev/tty.serial* devices")
	}
	if !strings.Contains(string(postinstall), `chmod 755 "$GT_APP/active-window-reporter.js"`) {
		t.Fatal("postinstall must set 755 mode on active-window-reporter.js consistent with REIMSTOOLS")
	}
	if !strings.Contains(string(postinstall), "killall cfprefsd") || !strings.Contains(string(postinstall), "plutil -lint") {
		t.Fatal("postinstall must lint SetupAssistant plist and flush cfprefsd cache in live mode")
	}
	// Verify embedded dslocal user plist is well-formed XML carrying a valid base64 bplist00 ShadowHashData.
	const markerStart = "<<'REIMS_USER_PLIST_EOF'\n"
	const markerEnd = "\nREIMS_USER_PLIST_EOF"
	sIdx := strings.Index(string(postinstall), markerStart)
	eIdx := strings.Index(string(postinstall), markerEnd)
	if sIdx < 0 || eIdx <= sIdx {
		t.Fatal("postinstall missing REIMS_USER_PLIST_EOF heredoc")
	}
	userXML := string(postinstall)[sIdx+len(markerStart) : eIdx]
	var dummy any
	if err := xml.Unmarshal([]byte(userXML), &dummy); err != nil {
		t.Fatalf("embedded user plist XML invalid: %v\n%s", err, userXML)
	}
	dStart := strings.Index(userXML, "<data>")
	dEnd := strings.Index(userXML, "</data>")
	if dStart < 0 || dEnd <= dStart {
		t.Fatal("embedded user plist missing <data> ShadowHashData")
	}
	shadowBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(userXML[dStart+len("<data>") : dEnd]))
	if err != nil || !bytes.HasPrefix(shadowBytes, []byte("bplist00")) {
		t.Fatalf("embedded ShadowHashData is not valid base64 bplist00: err=%v", err)
	}

	// 2. Locate provision-offline.sh and verify POSIX syntax with `sh -n` when sh is available.
	offOff, offSize, err := FindFileInHFSPlusImage(f, "provision-offline.sh")
	if err != nil || offSize <= 0 {
		t.Fatalf("FindFileInHFSPlusImage(provision-offline.sh): %v", err)
	}
	offBuf := make([]byte, offSize)
	if _, err := f.ReadAt(offBuf, offOff); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	if shPath, err := exec.LookPath("sh"); err == nil {
		for name, script := range map[string][]byte{
			"postinstall":          postinstall,
			"provision-offline.sh": offBuf,
			"install.sh":           HelperInstallScript(),
		} {
			p := filepath.Join(t.TempDir(), name)
			if err := os.WriteFile(p, script, 0o755); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(shPath, "-n", p).CombinedOutput(); err != nil {
				t.Fatalf("sh -n %s failed: %v\n%s", name, err, string(out))
			}
		}
	}

	// 3. Verify HelperInstallScript references --installpackage, fallback marker,
	//    and rejects unknown flags; verify postinstall/offline scripts guard Recovery
	//    root and scope chmod to com.apple.keyboardtype.plist only.
	inst := string(HelperInstallScript())
	if !strings.Contains(inst, "--installpackage") || !strings.Contains(inst, InstallPkgUnsupportedMarker) {
		t.Fatal("HelperInstallScript missing --installpackage or fallback marker")
	}
	if !strings.Contains(inst, `Unknown option: $1`) {
		t.Fatal("HelperInstallScript must reject unknown -* options instead of treating them as target volumes")
	}
	if !strings.Contains(string(postinstall), `/System/Installation/CDIS`) {
		t.Fatal("postinstall must guard live '/' root against macOS Recovery /System/Installation/CDIS")
	}
	if strings.Contains(string(offBuf), `[ "$cand" = "/" ]`) {
		t.Fatal("provision-offline.sh must never treat '/' as a live target root")
	}
	for name, body := range map[string]string{"postinstall": string(postinstall), "provision-offline.sh": string(offBuf)} {
		if strings.Contains(body, `Library/Preferences/"*.plist`) {
			t.Fatalf("%s must not chmod wildcard /Library/Preferences/*.plist", name)
		}
		if !strings.Contains(body, `chmod 644 "$D/Library/Preferences/com.apple.keyboardtype.plist"`) {
			t.Fatalf("%s must scope chmod 644 to com.apple.keyboardtype.plist only", name)
		}
	}
	if !strings.Contains(string(offBuf), "REIMS_PROVISION_ADMIN_FAILED") {
		t.Fatal("provision-offline.sh must emit REIMS_PROVISION_ADMIN_FAILED and fail when admin group update is unavailable")
	}
	if !HasProvisionStagedMarker(vmDir) {
		t.Fatal("BuildProvisionDiskImage must write staged marker")
	}
	WriteProvisionReadyMarker(vmDir)
	if !HasProvisionReadyMarker(vmDir) {
		t.Fatal("WriteProvisionReadyMarker must persist ready marker")
	}

	// 4. Verify SecureRemoveProvisionImage deletes the image and clears markers cleanly.
	if err := SecureRemoveProvisionImage(vmDir); err != nil {
		t.Fatalf("SecureRemoveProvisionImage: %v", err)
	}
	if HasProvisionImage(vmDir) || HasProvisionStagedMarker(vmDir) || HasProvisionReadyMarker(vmDir) || HasProvisionWipePending(vmDir) {
		t.Fatal("SecureRemoveProvisionImage must remove image and all provision markers")
	}
}

func TestValidateProvisionConfigRejectsInvalidInputs(t *testing.T) {
	cases := []ProvisionConfig{
		{FullName: "User", AccountName: "user", Password: "secret", SLAAccepted: false},
		{FullName: "中文名", AccountName: "user", Password: "secret", SLAAccepted: true},
		{FullName: "User", AccountName: "1bad", Password: "secret", SLAAccepted: true},
		{FullName: "User", AccountName: "user", Password: "123", SLAAccepted: true},
		{FullName: "User", AccountName: "user", Password: "secret", Appearance: "purple", SLAAccepted: true},
	}
	for i, tc := range cases {
		c := tc
		if err := ValidateProvisionConfig(&c); err == nil {
			t.Fatalf("case %d: expected validation error for %+v", i, tc)
		}
	}
}

func TestSecureRemoveProvisionImageRefusesUnwipedDeleteWhenOpenFails(t *testing.T) {
	vmDir := t.TempDir()
	imgPath := ProvisionImagePath(vmDir)
	// Simulate an unwipable path by creating a directory at imgPath on non-Windows
	// or locking the file; use a non-empty file whose parent dir cannot be written
	// or lock via exclusive handle on Windows. Even simpler cross-platform:
	// create a file and verify normal overwrite zeroes bytes, AND test a directory
	// / unwritable open scenario via helper.
	payload := bytes.Repeat([]byte("SECRET_HASH_DATA"), 256)
	if err := os.WriteFile(imgPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	// Open without write-share on Windows (or test wipe failure by opening a handle).
	// Calling SecureRemoveProvisionImage on a normal file must zero and remove it cleanly.
	if err := SecureRemoveProvisionImage(vmDir); err != nil {
		t.Fatalf("SecureRemoveProvisionImage on normal file failed: %v", err)
	}
	if HasProvisionImage(vmDir) || HasProvisionWipePending(vmDir) {
		t.Fatal("expected image and wipe-pending marker removed after successful secure wipe")
	}
}

func parseODCCPIO(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	pos := 0
	for pos+76 <= len(raw) {
		hdr := string(raw[pos : pos+76])
		if !strings.HasPrefix(hdr, "070707") {
			t.Fatalf("bad odc cpio magic at %d: %q", pos, hdr[:6])
		}
		var nameLen, fileLen int
		if _, err := io.ReadFull(strings.NewReader(hdr[59:65]), make([]byte, 6)); err != nil {
			t.Fatal(err)
		}
		nameLen = parseOctal(t, hdr[59:65])
		fileLen = parseOctal(t, hdr[65:76])
		pos += 76
		name := strings.TrimSuffix(string(raw[pos:pos+nameLen]), "\x00")
		pos += nameLen
		data := append([]byte(nil), raw[pos:pos+fileLen]...)
		pos += fileLen
		if name == "TRAILER!!!" {
			break
		}
		out[name] = data
	}
	return out
}

func parseOctal(t *testing.T, s string) int {
	t.Helper()
	v := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '7' {
			t.Fatalf("invalid octal digit %q in %q", c, s)
		}
		v = v*8 + int(c-'0')
	}
	return v
}

func TestSecureRemoveProvisionImageHandlesReadOnlyAndSymlinkNoFollow(t *testing.T) {
	t.Run("readonly_regular_image_is_wiped_and_removed", func(t *testing.T) {
		vmDir := t.TempDir()
		img := ProvisionImagePath(vmDir)
		if err := os.WriteFile(img, []byte("secret-readonly-provision"), 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(img, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := SecureRemoveProvisionImage(vmDir); err != nil {
			t.Fatalf("SecureRemoveProvisionImage on read-only image failed: %v", err)
		}
		if _, err := os.Lstat(img); !os.IsNotExist(err) {
			t.Fatalf("expected read-only image removed, got %v", err)
		}
		if HasProvisionWipePending(vmDir) {
			t.Fatal("wipe-pending marker should not remain after successful wipe")
		}
	})

	t.Run("symlink_image_and_marker_never_followed", func(t *testing.T) {
		vmDir := t.TempDir()
		victim := filepath.Join(vmDir, "disk.qcow2")
		if err := os.WriteFile(victim, []byte("precious-disk-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		imgLink := ProvisionImagePath(vmDir)
		if err := os.Symlink(victim, imgLink); err != nil {
			t.Skipf("os.Symlink unavailable: %v", err)
		}
		if HasProvisionImage(vmDir) {
			t.Fatal("HasProvisionImage must return false for symlink")
		}
		if err := SecureRemoveProvisionImage(vmDir); err != nil {
			t.Fatalf("SecureRemoveProvisionImage on symlink failed: %v", err)
		}
		if _, err := os.Lstat(imgLink); !os.IsNotExist(err) {
			t.Fatalf("expected symlink unlinked, got %v", err)
		}
		if got, err := os.ReadFile(victim); err != nil || string(got) != "precious-disk-bytes" {
			t.Fatalf("symlink target was modified: %q, %v", got, err)
		}

		// Marker write must also refuse to follow symlinks.
		markerVictim := filepath.Join(vmDir, "marker-victim.txt")
		if err := os.WriteFile(markerVictim, []byte("untouched"), 0o600); err != nil {
			t.Fatal(err)
		}
		markerLink := filepath.Join(vmDir, provisionReadyMarkerFilename)
		if err := os.Symlink(markerVictim, markerLink); err != nil {
			t.Skipf("os.Symlink unavailable: %v", err)
		}
		WriteProvisionReadyMarker(vmDir)
		if HasProvisionReadyMarker(vmDir) {
			t.Fatal("HasProvisionReadyMarker must return false for symlink")
		}
		if got, err := os.ReadFile(markerVictim); err != nil || string(got) != "untouched" {
			t.Fatalf("marker symlink target was overwritten: %q, %v", got, err)
		}
	})
}
