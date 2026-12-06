package installer

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	// ProvisionVolumeName is the HFS+ volume label mounted at /Volumes/REIMSPROV.
	ProvisionVolumeName = "REIMSPROV"
	// ProvisionImageFilename is the per-VM read-only provisioning disk stored
	// inside the VM directory and securely wiped on finish_install / DeleteVM.
	ProvisionImageFilename        = ".reims-go-provision.img"
	provisionStagedMarkerFilename = ".reims-go-provision-staged"
	provisionWipePendingFilename  = ".reims-go-provision-wipe"
	provisionReadyMarkerFilename  = ".reims-go-provision-ready"
	// ProvisionSerialReadyMarker is written to the serial console on first boot
	// of the installed macOS system by a self-deleting one-shot LaunchDaemon.
	ProvisionSerialReadyMarker = "REIMS_PROVISION_BOOT_OK"
	// InstallPkgUnsupportedMarker is emitted by REIMSHELP/install.sh when
	// startosinstall rejects --installpackage and falls back to plain install.
	InstallPkgUnsupportedMarker = "REIMS_INSTALLPKG_UNSUPPORTED"

	provisionPBKDF2Iterations = 40000
	provisionPBKDF2SaltLen    = 32
	provisionPBKDF2KeyLen     = 128
	provisionUserUID          = 501
	provisionUserGID          = 20
)

var (
	provisionAccountRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

// ProvisionGuestToolFile holds one Guest Tools file bundled into REIMSPROV and
// self-contained inside provision.pkg's Scripts archive so first-boot login
// starts Guest Tools without requiring a manual REIMSTOOLS mount.
type ProvisionGuestToolFile struct {
	Name string
	Mode uint32
	Data []byte
}

// ProvisionConfig describes the user-supplied offline first-boot provisioning
// settings. Plaintext Password is only used in memory to derive the macOS
// SALTED-SHA512-PBKDF2 ShadowHashData blob and is never written to disk.
type ProvisionConfig struct {
	FullName    string                   `json:"full_name"`
	AccountName string                   `json:"account_name"`
	Password    string                   `json:"password"`
	Appearance  string                   `json:"appearance,omitempty"` // "auto" | "light" | "dark"
	SLAAccepted bool                     `json:"sla_accepted"`
	GuestTools  []ProvisionGuestToolFile `json:"-"`
}

// ValidateProvisionConfig checks ASCII/safety constraints before building REIMSPROV.
func ValidateProvisionConfig(cfg *ProvisionConfig) error {
	if cfg == nil {
		return errors.New("provision config is nil")
	}
	cfg.FullName = strings.TrimSpace(cfg.FullName)
	cfg.AccountName = strings.ToLower(strings.TrimSpace(cfg.AccountName))
	cfg.Appearance = strings.ToLower(strings.TrimSpace(cfg.Appearance))
	if cfg.Appearance == "" {
		cfg.Appearance = "auto"
	}
	if !cfg.SLAAccepted {
		return errors.New("Apple software license agreement confirmation is required")
	}
	if cfg.FullName == "" || !isPrintableASCII(cfg.FullName) {
		return errors.New("full_name must be non-empty printable ASCII")
	}
	if !provisionAccountRE.MatchString(cfg.AccountName) {
		return errors.New("account_name must match ^[a-z][a-z0-9_-]{0,31}$")
	}
	if len(cfg.Password) < 4 || !isPrintableASCII(cfg.Password) {
		return errors.New("password must be at least 4 printable ASCII characters")
	}
	switch cfg.Appearance {
	case "auto", "light", "dark":
	default:
		return fmt.Errorf("invalid appearance %q (want auto, light, or dark)", cfg.Appearance)
	}
	return nil
}

func isPrintableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

// ProvisionImagePath returns the per-VM REIMSPROV image path inside vmDir.
func ProvisionImagePath(vmDir string) string {
	if strings.TrimSpace(vmDir) == "" {
		return ""
	}
	return filepath.Join(vmDir, ProvisionImageFilename)
}

// HasProvisionImage reports whether vmDir currently holds a non-empty REIMSPROV image.
func HasProvisionImage(vmDir string) bool {
	p := ProvisionImagePath(vmDir)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir() && st.Size() > 0
}

func provisionMarkerExists(vmDir, name string) bool {
	if strings.TrimSpace(vmDir) == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(vmDir, name))
	return err == nil && !st.IsDir()
}

func writeProvisionMarker(vmDir, name string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(vmDir, name), []byte("1\n"), 0o600)
}

func removeProvisionMarker(vmDir, name string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	_ = os.Remove(filepath.Join(vmDir, name))
}

// HasProvisionStagedMarker reports whether a freshly staged REIMSPROV image is
// waiting for its first boot (even when the VM has no installer or recovery
// marker yet).
func HasProvisionStagedMarker(vmDir string) bool {
	return provisionMarkerExists(vmDir, provisionStagedMarkerFilename)
}

// ClearProvisionStagedMarker consumes the one-shot staged marker once REIMSPROV
// is attached to a non-installer/non-recovery boot or cleared.
func ClearProvisionStagedMarker(vmDir string) {
	removeProvisionMarker(vmDir, provisionStagedMarkerFilename)
}

// HasProvisionWipePending reports whether a previous SecureRemoveProvisionImage
// could not delete the image (for example because QEMU still held it open on
// Windows) and the next cold start must securely wipe it without re-attaching.
func HasProvisionWipePending(vmDir string) bool {
	return provisionMarkerExists(vmDir, provisionWipePendingFilename)
}

// WriteProvisionReadyMarker records that REIMS_PROVISION_BOOT_OK was observed
// on the serial console so the status persists across reboots and app restarts
// until finish_install completes.
func WriteProvisionReadyMarker(vmDir string) {
	writeProvisionMarker(vmDir, provisionReadyMarkerFilename)
}

// HasProvisionReadyMarker reports whether vmDir has a persisted provision-ready marker.
func HasProvisionReadyMarker(vmDir string) bool {
	return provisionMarkerExists(vmDir, provisionReadyMarkerFilename)
}

// ClearProvisionReadyMarker removes any persisted provision-ready marker.
func ClearProvisionReadyMarker(vmDir string) {
	removeProvisionMarker(vmDir, provisionReadyMarkerFilename)
}

// SecureRemoveProvisionImage overwrites <vmDir>/.reims-go-provision.img with
// zeros and removes it so password hashes and per-VM tokens do not linger after
// finish_install or VM deletion. If removal fails (for example while QEMU holds
// the file open on Windows), a pending-wipe marker is written so the next cold
// start retries wiping and never re-attaches the image.
func SecureRemoveProvisionImage(vmDir string) error {
	ClearProvisionStagedMarker(vmDir)
	ClearProvisionReadyMarker(vmDir)
	p := ProvisionImagePath(vmDir)
	if p == "" {
		return nil
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			removeProvisionMarker(vmDir, provisionWipePendingFilename)
			return nil
		}
		writeProvisionMarker(vmDir, provisionWipePendingFilename)
		return err
	}
	if !st.IsDir() && st.Size() > 0 {
		_ = os.Chmod(p, 0o600)
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		if err != nil {
			writeProvisionMarker(vmDir, provisionWipePendingFilename)
			return fmt.Errorf("open provisioning image for secure wipe: %w", err)
		}
		zeros := make([]byte, 64*1024)
		rem := st.Size()
		var wipeErr error
		for rem > 0 {
			n := int64(len(zeros))
			if rem < n {
				n = rem
			}
			written, werr := f.Write(zeros[:n])
			if werr != nil {
				wipeErr = fmt.Errorf("overwrite provisioning image: %w", werr)
				break
			}
			rem -= int64(written)
		}
		if wipeErr == nil {
			if serr := f.Sync(); serr != nil {
				wipeErr = fmt.Errorf("sync wiped provisioning image: %w", serr)
			}
		}
		if cerr := f.Close(); cerr != nil && wipeErr == nil {
			wipeErr = fmt.Errorf("close wiped provisioning image: %w", cerr)
		}
		if wipeErr != nil {
			// Refuse to unlink an unwiped credential image; mark wipe-pending
			// so the next cold start retries full overwrite before deletion.
			writeProvisionMarker(vmDir, provisionWipePendingFilename)
			return wipeErr
		}
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		writeProvisionMarker(vmDir, provisionWipePendingFilename)
		return err
	}
	removeProvisionMarker(vmDir, provisionWipePendingFilename)
	return nil
}

// BuildProvisionDiskImage validates cfg, derives the macOS SALTED-SHA512-PBKDF2
// ShadowHashData binary plist in memory (never persisting plaintext password),
// builds a pure-Go XAR Distribution flat package (`provision.pkg`) and an
// equivalent Recovery fallback script (`provision-offline.sh`), and writes a
// read-only HFS+ disk image ("REIMSPROV") to <vmDir>/.reims-go-provision.img.
func BuildProvisionDiskImage(vmDir string, cfg ProvisionConfig) (string, error) {
	if strings.TrimSpace(vmDir) == "" {
		return "", errors.New("VM directory is required")
	}
	if err := ValidateProvisionConfig(&cfg); err != nil {
		return "", err
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return "", err
	}

	shadowBPlist, err := deriveMacOSShadowHashBPlist(cfg.Password, provisionPBKDF2Iterations)
	if err != nil {
		return "", err
	}
	shadowB64 := base64.StdEncoding.EncodeToString(shadowBPlist)
	userUUID, err := newUpperUUIDv4()
	if err != nil {
		return "", err
	}

	postinstall := renderProvisionScript(cfg, shadowB64, userUUID, true)
	offlineScript := renderProvisionScript(cfg, shadowB64, userUUID, false)

	pkgBytes, err := buildDistributionPkg(postinstall, cfg.GuestTools)
	if err != nil {
		return "", fmt.Errorf("build provision.pkg: %w", err)
	}

	files := []HFSFile{
		{
			Name: "provision.pkg",
			Mode: 0o100644,
			Size: int64(len(pkgBytes)),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(pkgBytes)), nil },
		},
		{
			Name: "provision-offline.sh",
			Mode: 0o100755,
			Size: int64(len(offlineScript)),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(offlineScript)), nil },
		},
	}
	for _, gt := range cfg.GuestTools {
		if strings.TrimSpace(gt.Name) == "" || len(gt.Data) == 0 {
			continue
		}
		name := "gt-" + filepath.Base(gt.Name)
		data := append([]byte(nil), gt.Data...)
		mode := uint16(gt.Mode)
		if mode == 0 {
			mode = 0o100644
		}
		files = append(files, HFSFile{
			Name: name,
			Mode: mode,
			Size: int64(len(data)),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		})
	}

	outPath := ProvisionImagePath(vmDir)
	if err := BuildHFSPlusDiskImage(outPath, ProvisionVolumeName, files); err != nil {
		return "", fmt.Errorf("build REIMSPROV image: %w", err)
	}
	removeProvisionMarker(vmDir, provisionWipePendingFilename)
	removeProvisionMarker(vmDir, provisionReadyMarkerFilename)
	writeProvisionMarker(vmDir, provisionStagedMarkerFilename)
	return outPath, nil
}

// deriveMacOSShadowHashBPlist derives Apple's SALTED-SHA512-PBKDF2 ShadowHashData
// binary property list (bplist00). Plaintext password is only used in memory.
func deriveMacOSShadowHashBPlist(password string, iterations int) ([]byte, error) {
	salt := make([]byte, provisionPBKDF2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generate PBKDF2 salt: %w", err)
	}
	entropy, err := pbkdf2.Key(sha512.New, password, salt, iterations, provisionPBKDF2KeyLen)
	if err != nil {
		return nil, fmt.Errorf("derive PBKDF2-SHA512 key: %w", err)
	}
	return encodeShadowHashBPlist(entropy, salt, iterations)
}

// encodeShadowHashBPlist encodes the exact Apple bplist00 binary property list
// for {"SALTED-SHA512-PBKDF2": {"entropy": <data>, "iterations": <int>, "salt": <data>}}.
func encodeShadowHashBPlist(entropy, salt []byte, iterations int) ([]byte, error) {
	if len(entropy) != provisionPBKDF2KeyLen {
		return nil, fmt.Errorf("invalid entropy length %d (want %d)", len(entropy), provisionPBKDF2KeyLen)
	}
	if len(salt) != provisionPBKDF2SaltLen {
		return nil, fmt.Errorf("invalid salt length %d (want %d)", len(salt), provisionPBKDF2SaltLen)
	}
	if iterations <= 0 || iterations > 0x7fffffff {
		return nil, fmt.Errorf("invalid PBKDF2 iterations %d", iterations)
	}

	var buf bytes.Buffer
	buf.WriteString("bplist00")

	var offsets [9]uint16
	record := func(idx int) {
		offsets[idx] = uint16(buf.Len())
	}
	writeCounted := func(base byte, n int) {
		if n < 15 {
			buf.WriteByte(base | byte(n))
			return
		}
		buf.WriteByte(base | 0x0F)
		switch {
		case n <= 0xFF:
			buf.WriteByte(0x10)
			buf.WriteByte(byte(n))
		case n <= 0xFFFF:
			buf.WriteByte(0x11)
			var b [2]byte
			binary.BigEndian.PutUint16(b[:], uint16(n))
			buf.Write(b[:])
		default:
			buf.WriteByte(0x12)
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], uint32(n))
			buf.Write(b[:])
		}
	}
	writeASCII := func(idx int, s string) {
		record(idx)
		writeCounted(0x50, len(s))
		buf.WriteString(s)
	}
	writeData := func(idx int, d []byte) {
		record(idx)
		writeCounted(0x40, len(d))
		buf.Write(d)
	}

	// Object 0: root dict { obj[1]: obj[2] }
	record(0)
	buf.Write([]byte{0xD1, 1, 2})

	// Object 1: "SALTED-SHA512-PBKDF2"
	writeASCII(1, "SALTED-SHA512-PBKDF2")

	// Object 2: inner dict { obj[3]: obj[4], obj[5]: obj[6], obj[7]: obj[8] }
	record(2)
	buf.Write([]byte{0xD3, 3, 5, 7, 4, 6, 8})

	// Object 3 & 4: "entropy" -> 128-byte data
	writeASCII(3, "entropy")
	writeData(4, entropy)

	// Object 5 & 6: "iterations" -> 4-byte unsigned big-endian int
	writeASCII(5, "iterations")
	record(6)
	buf.WriteByte(0x12)
	var iterBuf [4]byte
	binary.BigEndian.PutUint32(iterBuf[:], uint32(iterations))
	buf.Write(iterBuf[:])

	// Object 7 & 8: "salt" -> 32-byte data
	writeASCII(7, "salt")
	writeData(8, salt)

	offsetTableOffset := uint64(buf.Len())
	for _, off := range offsets {
		var ob [2]byte
		binary.BigEndian.PutUint16(ob[:], off)
		buf.Write(ob[:])
	}

	// 32-byte bplist00 trailer
	var trailer [32]byte
	trailer[6] = 2 // offsetIntSize = 2 bytes
	trailer[7] = 1 // objectRefSize = 1 byte
	binary.BigEndian.PutUint64(trailer[8:16], uint64(len(offsets)))
	binary.BigEndian.PutUint64(trailer[16:24], 0) // topObject = 0
	binary.BigEndian.PutUint64(trailer[24:32], offsetTableOffset)
	buf.Write(trailer[:])
	return buf.Bytes(), nil
}

func newUpperUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return strings.ToUpper(fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])), nil
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func xmlEscapeText(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// renderLocalUserPlistXML builds the Apple dslocal user plist XML directly in
// Go so special printable ASCII characters in FullName (such as $, `, \, &) are
// safely XML-escaped and never subject to shell expansion.
func renderLocalUserPlistXML(cfg ProvisionConfig, shadowB64, userUUID string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>ShadowHashData</key>
  <array>
    <data>%s</data>
  </array>
  <key>authentication_authority</key>
  <array>
    <string>;ShadowHash;HASHLIST:&lt;SALTED-SHA512-PBKDF2&gt;</string>
  </array>
  <key>generateduid</key>
  <array>
    <string>%s</string>
  </array>
  <key>gid</key>
  <array>
    <string>%d</string>
  </array>
  <key>home</key>
  <array>
    <string>/Users/%s</string>
  </array>
  <key>name</key>
  <array>
    <string>%s</string>
  </array>
  <key>passwd</key>
  <array>
    <string>********</string>
  </array>
  <key>realname</key>
  <array>
    <string>%s</string>
  </array>
  <key>shell</key>
  <array>
    <string>/bin/zsh</string>
  </array>
  <key>uid</key>
  <array>
    <string>%d</string>
  </array>
</dict>
</plist>
`, shadowB64, userUUID, provisionUserGID, cfg.AccountName, cfg.AccountName, xmlEscapeText(cfg.FullName), provisionUserUID)
}

// renderProvisionScript creates an original POSIX shell script used either as
// the `postinstall` inside provision.pkg (isPostinstall=true, executed under
// macOS bootinstalld on live `/`) or as the standalone Recovery fallback script
// `provision-offline.sh` (isPostinstall=false, executed against an offline Data volume).
func renderProvisionScript(cfg ProvisionConfig, shadowB64, userUUID string, isPostinstall bool) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("set -eu\n\n")
	if isPostinstall {
		b.WriteString("TARGET_ARG=\"${3:-/}\"\n")
		b.WriteString("SCRIPT_DIR=\"$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)\"\n")
		b.WriteString("GT_SRC=\"$SCRIPT_DIR/guest-tools\"\n")
		b.WriteString("GT_PREFIX=\"\"\n")
	} else {
		b.WriteString("TARGET_ARG=\"${1:-}\"\n")
		b.WriteString("SCRIPT_DIR=\"$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)\"\n")
		b.WriteString("GT_SRC=\"$SCRIPT_DIR\"\n")
		b.WriteString("GT_PREFIX=\"gt-\"\n")
	}

	fmt.Fprintf(&b, "ACCOUNT=%s\n", shSingleQuote(cfg.AccountName))
	fmt.Fprintf(&b, "FULL_NAME=%s\n", shSingleQuote(cfg.FullName))
	fmt.Fprintf(&b, "APPEARANCE=%s\n", shSingleQuote(cfg.Appearance))
	fmt.Fprintf(&b, "USER_UID=%d\n", provisionUserUID)
	fmt.Fprintf(&b, "USER_GID=%d\n", provisionUserGID)
	fmt.Fprintf(&b, "USER_UUID=%s\n", shSingleQuote(userUUID))
	fmt.Fprintf(&b, "SHADOW_B64=%s\n", shSingleQuote(shadowB64))
	fmt.Fprintf(&b, "SERIAL_MARKER=%s\n\n", shSingleQuote(ProvisionSerialReadyMarker))

	userPlistXML := renderLocalUserPlistXML(cfg, shadowB64, userUUID)

	liveRootGuard := ""
	if isPostinstall {
		liveRootGuard = `        # Only allow live "/" when running inside a booted macOS system (bootinstalld),
        # never inside macOS Recovery / Installer Base System (which contains /System/Installation/CDIS).
        if [ "$cand" = "/" ] && [ ! -d "/System/Installation/CDIS" ] && [ -d "/private/var/db/dslocal/nodes/Default" ]; then
            echo ""
            return 0
        fi
`
	}

	b.WriteString(`log() { echo "reims-provision: $*"; }

# Locate the writable macOS Data volume without touching the Sealed System Volume.
resolve_data_root() {
    cand="$1"
    if [ -n "$cand" ]; then
` + liveRootGuard + `        if [ -d "$cand/System/Volumes/Data/private/var/db/dslocal/nodes/Default" ]; then
            echo "$cand/System/Volumes/Data"
            return 0
        fi
        if [ -d "${cand} - Data/private/var/db/dslocal/nodes/Default" ]; then
            echo "${cand} - Data"
            return 0
        fi
        if [ -d "$cand/private/var/db/dslocal/nodes/Default" ]; then
            echo "$cand"
            return 0
        fi
    fi

    for v in /Volumes/*; do
        [ -d "$v" ] || continue
        case "$v" in
            */Installer|*/REIMSHELP|*/REIMSPROV|*/REIMSTOOLS|*/RECOVERY|*/OPENCORE|*/"macOS Base System"|*/"Image Volume")
                continue ;;
        esac
        if diskutil info "$v" 2>/dev/null | grep -Eq 'APFS Volume Role:[[:space:]]*Data'; then
            if [ -d "$v/private/var/db/dslocal/nodes/Default" ]; then
                echo "$v"
                return 0
            fi
        fi
    done

    for v in /Volumes/*; do
        [ -d "$v/private/var/db/dslocal/nodes/Default" ] || continue
        case "$v" in
            */Installer|*/REIMSHELP|*/REIMSPROV|*/REIMSTOOLS|*/RECOVERY|*/OPENCORE|*/"macOS Base System"|*/"Image Volume")
                continue ;;
        esac
        echo "$v"
        return 0
    done

    if command -v diskutil >/dev/null 2>&1; then
        for dev in $(diskutil apfs list 2>/dev/null | awk '/APFS Volume Disk \(Role\):/ && /Data/ {print $6}'); do
            diskutil mount "$dev" >/dev/null 2>&1 || true
            mp=$(diskutil info "$dev" 2>/dev/null | awk -F':[[:space:]]*' '/Mount Point:/ {print $2; exit}')
            if [ -n "$mp" ] && [ -d "$mp/private/var/db/dslocal/nodes/Default" ]; then
                echo "$mp"
                return 0
            fi
        done
    fi
    return 1
}

D=$(resolve_data_root "$TARGET_ARG" || true)
DS="$D/private/var/db/dslocal/nodes/Default"
if [ ! -d "$DS" ] || { [ -z "$D" ] && [ -d "/System/Installation/CDIS" ]; }; then
    log "REIMS_PROVISION_TARGET_FAILED: could not locate target Data volume dslocal node" >&2
    exit 1
fi
log "target data root: ${D:-/}"

# 1. Create local administrator account using SALTED-SHA512-PBKDF2 ShadowHashData
#    only (zero plaintext password on disk):
#    - Live booted macOS (bootinstalld, D=""): talk to opendirectoryd via Apple's
#      native OpenDirectory.framework (JXA NSData) + dseditgroup, which works cleanly
#      with SIP enabled where /private/var/db/dslocal is protected.
#    - Offline Recovery (D="/Volumes/..."): write the dslocal binary plist and
#      admin.plist directly on the target APFS Data volume.
if [ -z "$D" ]; then
    REIMS_ACCOUNT="$ACCOUNT" \
    REIMS_FULL_NAME="$FULL_NAME" \
    REIMS_USER_UID="$USER_UID" \
    REIMS_USER_GID="$USER_GID" \
    REIMS_USER_UUID="$USER_UUID" \
    REIMS_SHADOW_B64="$SHADOW_B64" \
    /usr/bin/osascript -l JavaScript <<'REIMS_OD_JXA_EOF'
ObjC.import('Foundation');
ObjC.import('OpenDirectory');
var env = $.NSProcessInfo.processInfo.environment;
function envStr(k) { return ObjC.unwrap(env.objectForKey(k)); }
var acct = envStr('REIMS_ACCOUNT');
var full = envStr('REIMS_FULL_NAME');
var uid = envStr('REIMS_USER_UID');
var gid = envStr('REIMS_USER_GID');
var uuid = envStr('REIMS_USER_UUID');
var shadowB64 = envStr('REIMS_SHADOW_B64');

var err = Ref();
var node = $.ODNode.nodeWithSessionNameError($.ODSession.defaultSession, '/Local/Default', err);
if (node.isNil()) {
  throw new Error('ODNode open failed: ' + ObjC.unwrap(err[0].localizedDescription));
}
var existing = node.recordWithRecordTypeNameAttributesError('dsRecTypeStandard:Users', acct, $(), $());
if (!existing.isNil()) {
  console.log('reims-provision: live account ' + acct + ' already exists; preserving');
} else {
  var shadowData = $.NSData.alloc.initWithBase64EncodedStringOptions(shadowB64, 0);
  if (shadowData.isNil()) {
    throw new Error('decode ShadowHashData base64 failed');
  }
  var attrs = $.NSMutableDictionary.dictionary;
  function putStr(k, v) { attrs.setObjectForKey($.NSArray.arrayWithObject($(v)), $(k)); }
  putStr('dsAttrTypeStandard:UniqueID', uid);
  putStr('dsAttrTypeStandard:PrimaryGroupID', gid);
  putStr('dsAttrTypeStandard:RealName', full);
  putStr('dsAttrTypeStandard:NFSHomeDirectory', '/Users/' + acct);
  putStr('dsAttrTypeStandard:UserShell', '/bin/zsh');
  putStr('dsAttrTypeStandard:GeneratedUID', uuid);
  putStr('dsAttrTypeStandard:Password', '********');
  putStr('dsAttrTypeStandard:AuthenticationAuthority', ';ShadowHash;HASHLIST:<SALTED-SHA512-PBKDF2>');
  attrs.setObjectForKey($.NSArray.arrayWithObject(shadowData), $('dsAttrTypeNative:ShadowHashData'));

  var createErr = Ref();
  var rec = node.createRecordWithRecordTypeNameAttributesError('dsRecTypeStandard:Users', acct, attrs, createErr);
  if (rec.isNil()) {
    throw new Error('ODNode createRecord failed: ' + ObjC.unwrap(createErr[0].localizedDescription));
  }
  console.log('reims-provision: created live OpenDirectory user ' + acct);
}
REIMS_OD_JXA_EOF
    if [ -x /usr/sbin/dseditgroup ]; then
        /usr/sbin/dseditgroup -o edit -a "$ACCOUNT" -t user admin
    else
        /usr/bin/dscl . -append /Groups/admin GroupMembership "$ACCOUNT"
    fi
    log "added live account $ACCOUNT to admin group"
else
    USER_PLIST="$DS/users/$ACCOUNT.plist"
    mkdir -p "$DS/users"
    if [ ! -f "$USER_PLIST" ]; then
        cat >"$USER_PLIST" <<'REIMS_USER_PLIST_EOF'
` + userPlistXML + `REIMS_USER_PLIST_EOF
        /usr/bin/plutil -convert binary1 "$USER_PLIST" 2>/dev/null || true
        chown 0:0 "$USER_PLIST" 2>/dev/null || true
        chmod 600 "$USER_PLIST"
        log "wrote offline local admin user plist $USER_PLIST"
    else
        log "account plist $USER_PLIST already exists; preserving"
    fi

    ADMIN_PLIST="$DS/groups/admin.plist"
    if [ -f "$ADMIN_PLIST" ] && [ -x /usr/libexec/PlistBuddy ]; then
        if ! /usr/libexec/PlistBuddy -c "Print :users" "$ADMIN_PLIST" 2>/dev/null | grep -Eq "^[[:space:]]+$ACCOUNT$"; then
            /usr/libexec/PlistBuddy -c "Add :users array" "$ADMIN_PLIST" 2>/dev/null || true
            /usr/libexec/PlistBuddy -c "Add :users: string $ACCOUNT" "$ADMIN_PLIST"
        fi
        if ! /usr/libexec/PlistBuddy -c "Print :groupmembers" "$ADMIN_PLIST" 2>/dev/null | grep -Eq "^[[:space:]]+$USER_UUID$"; then
            /usr/libexec/PlistBuddy -c "Add :groupmembers array" "$ADMIN_PLIST" 2>/dev/null || true
            /usr/libexec/PlistBuddy -c "Add :groupmembers: string $USER_UUID" "$ADMIN_PLIST"
        fi
        chown 0:0 "$ADMIN_PLIST" 2>/dev/null || true
        chmod 600 "$ADMIN_PLIST" 2>/dev/null || true
        log "added $ACCOUNT to offline admin group plist"
    else
        log "REIMS_PROVISION_ADMIN_FAILED: missing $ADMIN_PLIST or /usr/libexec/PlistBuddy" >&2
        exit 1
    fi
fi

H="$D/Users/$ACCOUNT"
mkdir -p "$H/Desktop" "$H/Documents" "$H/Downloads" "$H/Library/Preferences" "$H/Library/LaunchAgents" "$H/Library/Application Support"

# 2. Mark Setup Assistant completed (user explicitly confirmed Apple SLA before creation).
touch "$D/private/var/db/.AppleSetupDone"
chown 0:0 "$D/private/var/db/.AppleSetupDone" 2>/dev/null || true
chmod 400 "$D/private/var/db/.AppleSetupDone" 2>/dev/null || true
touch "$D/private/var/db/.AppleDiagnosticsSetupDone" 2>/dev/null || true
rm -f "$D/private/var/db/.AppleSetupTermsOfService"* 2>/dev/null || true

SYS_VER="26.9.9"
SYS_BLD="25Z999"
if [ -x /usr/libexec/PlistBuddy ] && [ -f "$D/System/Library/CoreServices/SystemVersion.plist" ]; then
    SYS_VER=$(/usr/libexec/PlistBuddy -c "Print :ProductVersion" "$D/System/Library/CoreServices/SystemVersion.plist" 2>/dev/null || echo "$SYS_VER")
    SYS_BLD=$(/usr/libexec/PlistBuddy -c "Print :ProductBuildVersion" "$D/System/Library/CoreServices/SystemVersion.plist" 2>/dev/null || echo "$SYS_BLD")
fi

SA="$H/Library/Preferences/com.apple.SetupAssistant.plist"
for key in \
    DidSeeAccessibility DidSeeActivationLock DidSeeAppearance DidSeeAppearanceSetup \
    DidSeeApplePaySetup DidSeeAppStore DidSeeAutoUpdatePrompt DidSeeAvatarSetup \
    DidSeeCloudSetup DidSeeiCloudLoginForStorageServices DidSeeIntelligence \
    DidSeeLockdownMode DidSeePrivacy DidSeeScreenTime DidSeeSiriSetup \
    DidSeeSyncSetup DidSeeSyncSetup2 DidSeeTermsOfAddress DidSeeTouchIDSetup \
    DidSeeTrueTone DidSeeWallpaper SkipFirstLoginOptimization MiniBuddyLaunchedPostMigration; do
    defaults write "$SA" "$key" -bool true || true
done
defaults write "$SA" MiniBuddyLaunchReason -int 0 || true
defaults write "$SA" MiniBuddyShouldLaunchToResumeSetup -bool false || true
defaults write "$SA" GestureMovieSeen -string "none" || true
defaults write "$SA" LastSeenCloudProductVersion -string "$SYS_VER" || true
defaults write "$SA" LastSeenBuddyBuildVersion -string "$SYS_BLD" || true
log "configured SetupAssistant skip markers (ver=$SYS_VER build=$SYS_BLD)"

# 3. Apply appearance preference.
GP="$H/Library/Preferences/.GlobalPreferences.plist"
case "$APPEARANCE" in
    dark)
        defaults write "$GP" AppleInterfaceStyle -string "Dark" || true
        defaults delete "$GP" AppleInterfaceStyleSwitchesAutomatically 2>/dev/null || true
        ;;
    auto)
        defaults write "$GP" AppleInterfaceStyleSwitchesAutomatically -bool true || true
        ;;
    light)
        defaults delete "$GP" AppleInterfaceStyle 2>/dev/null || true
        defaults delete "$GP" AppleInterfaceStyleSwitchesAutomatically 2>/dev/null || true
        ;;
esac

# 4. Pre-declare QEMU USB keyboard (vendor 0x0627 = 1575, product 1) as ANSI (40)
#    so Keyboard Setup Assistant does not pop up on first login.
mkdir -p "$D/Library/Preferences"
defaults write "$D/Library/Preferences/com.apple.keyboardtype.plist" keyboardtype -dict-add "1-1575-0" -int 40 || true

# 5. Stage Reims Guest Tools for automatic start on first login (active once NAT is enabled).
if [ -f "$GT_SRC/${GT_PREFIX}config" ] && [ -f "$GT_SRC/${GT_PREFIX}guest-tools.sh" ]; then
    GT_APP="$H/Library/Application Support/ReimsGuestTools"
    mkdir -p "$GT_APP" "$H/ReimsShare" "$H/ReimsShareMount"
    cp "$GT_SRC/${GT_PREFIX}config" "$GT_APP/config"
    cp "$GT_SRC/${GT_PREFIX}guest-tools.sh" "$GT_APP/guest-tools.sh"
    if [ -f "$GT_SRC/${GT_PREFIX}drop-resolve.js" ]; then
        cp "$GT_SRC/${GT_PREFIX}drop-resolve.js" "$GT_APP/drop-resolve.js"
        chmod 755 "$GT_APP/drop-resolve.js"
    fi
    if [ -f "$GT_SRC/${GT_PREFIX}active-window-reporter.js" ]; then
        cp "$GT_SRC/${GT_PREFIX}active-window-reporter.js" "$GT_APP/active-window-reporter.js"
        chmod 755 "$GT_APP/active-window-reporter.js"
    fi
    chmod 600 "$GT_APP/config"
    chmod 755 "$GT_APP/guest-tools.sh"
    [ -e "$H/Desktop/ReimsShare" ] || ln -s "/Users/$ACCOUNT/ReimsShare" "$H/Desktop/ReimsShare" 2>/dev/null || true

    CF_ENC="0x$(printf '%X' "$USER_UID"):0x08000100:0x08000100"
    cat >"$H/Library/LaunchAgents/com.reimsgo.guest-tools.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.reimsgo.guest-tools</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>LANG</key>
    <string>en_US.UTF-8</string>
    <key>LC_ALL</key>
    <string>en_US.UTF-8</string>
    <key>__CF_USER_TEXT_ENCODING</key>
    <string>$CF_ENC</string>
  </dict>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string>/Users/$ACCOUNT/Library/Application Support/ReimsGuestTools/guest-tools.sh</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>/Users/$ACCOUNT/Library/Application Support/ReimsGuestTools/agent.log</string>
  <key>StandardErrorPath</key>
  <string>/Users/$ACCOUNT/Library/Application Support/ReimsGuestTools/agent.log</string>
</dict>
</plist>
EOF
    chmod 644 "$H/Library/LaunchAgents/com.reimsgo.guest-tools.plist"
    log "staged Guest Tools LaunchAgent"
fi

# 6. Record a lightweight non-blocking completion marker (avoid opening
#    ISA 16550 UART device nodes, which can block under QEMU Q35 and stall bootinstalld).
touch "$D/private/var/db/.reims-provision-done" 2>/dev/null || true
logger "$SERIAL_MARKER" 2>/dev/null || true

chown -R "$USER_UID:$USER_GID" "$H" 2>/dev/null || true
chmod 600 "$SA" "$GP" 2>/dev/null || true
chmod 644 "$D/Library/Preferences/com.apple.keyboardtype.plist" 2>/dev/null || true
if [ -x /usr/bin/plutil ]; then
    /usr/bin/plutil -lint "$SA" >/dev/null 2>&1 || log "warning: SetupAssistant plist lint check failed"
fi
if [ -z "$D" ]; then
    # Running live as root (bootinstalld): flush cfprefsd cache after chown so
    # root-cached preferences do not shadow the new user's SetupAssistant plist.
    /usr/bin/killall -u "$ACCOUNT" cfprefsd 2>/dev/null || true
    /usr/bin/killall cfprefsd 2>/dev/null || true
fi
sync
sync
log "offline provisioning complete"
`)
	return b.String()
}

// buildDistributionPkg constructs a pure-Go Apple XAR v1 payload-free
// Distribution flat package compatible with `installer` / `startosinstall --installpackage`.
func buildDistributionPkg(postinstall string, guestTools []ProvisionGuestToolFile) ([]byte, error) {
	// 1. Build gzipped POSIX odc CPIO Scripts archive containing ./postinstall and ./guest-tools/*.
	var cpioEntries []cpioEntry
	cpioEntries = append(cpioEntries, cpioEntry{
		name: "./postinstall",
		mode: 0o100755,
		data: []byte(postinstall),
	})
	hasGT := false
	for _, gt := range guestTools {
		if strings.TrimSpace(gt.Name) != "" && len(gt.Data) > 0 {
			hasGT = true
			break
		}
	}
	if hasGT {
		cpioEntries = append(cpioEntries, cpioEntry{
			name: "./guest-tools",
			mode: 0o040755,
		})
		for _, gt := range guestTools {
			if strings.TrimSpace(gt.Name) == "" || len(gt.Data) == 0 {
				continue
			}
			mode := gt.Mode
			if mode == 0 {
				mode = 0o100644
			}
			cpioEntries = append(cpioEntries, cpioEntry{
				name: "./guest-tools/" + filepath.Base(gt.Name),
				mode: mode,
				data: gt.Data,
			})
		}
	}
	scriptsGZ, err := buildGzippedODCCPIO(cpioEntries)
	if err != nil {
		return nil, err
	}

	distributionXML := []byte(`<?xml version="1.0" encoding="utf-8"?>
<installer-gui-script minSpecVersion="2">
    <options customize="never" require-scripts="false" hostArchitectures="x86_64,arm64"/>
    <choices-outline>
        <line choice="default">
            <line choice="org.reimsgo.provision"/>
        </line>
    </choices-outline>
    <choice id="default"/>
    <choice id="org.reimsgo.provision" visible="false">
        <pkg-ref id="org.reimsgo.provision"/>
    </choice>
    <pkg-ref id="org.reimsgo.provision" version="1.0.0" onConclusion="none">#reims-provision.pkg</pkg-ref>
</installer-gui-script>
`)

	packageInfoXML := []byte(`<?xml version="1.0" encoding="utf-8"?>
<pkg-info format-version="2" identifier="org.reimsgo.provision" version="1.0.0" install-location="/" auth="root">
    <scripts>
        <postinstall file="./postinstall"/>
    </scripts>
</pkg-info>
`)

	return buildXARArchive(distributionXML, packageInfoXML, scriptsGZ)
}

type cpioEntry struct {
	name string
	mode uint32
	data []byte
}

// buildGzippedODCCPIO packs entries into a gzip-compressed POSIX.1-1988 odc
// ("070707") CPIO archive, matching Apple pkgbuild's Scripts/Payload format.
func buildGzippedODCCPIO(entries []cpioEntry) ([]byte, error) {
	var raw bytes.Buffer
	now := uint64(time.Now().UTC().Unix())
	writeEntry := func(ino uint32, mode uint32, nlink uint32, name string, data []byte) {
		nameBytes := append([]byte(name), 0)
		// 76-byte ASCII octal odc header:
		// magic(6) dev(6) ino(6) mode(6) uid(6) gid(6) nlink(6) rdev(6) mtime(11) namesize(6) filesize(11)
		fmt.Fprintf(&raw, "070707%06o%06o%06o%06o%06o%06o%06o%011o%06o%011o",
			0, ino, mode, 0, 0, nlink, 0, now, len(nameBytes), len(data))
		raw.Write(nameBytes)
		raw.Write(data)
	}
	for i, e := range entries {
		nlink := uint32(1)
		if (e.mode & 0o170000) == 0o040000 {
			nlink = 2
		}
		writeEntry(uint32(i+1), e.mode, nlink, e.name, e.data)
	}
	writeEntry(0, 0, 1, "TRAILER!!!", nil)

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return gzBuf.Bytes(), nil
}

// buildXARArchive writes a valid XAR v1 flat package with SHA-1 TOC & file checksums.
func buildXARArchive(distributionXML, packageInfoXML, scriptsGZ []byte) ([]byte, error) {
	// Heap layout:
	// [0..20): SHA-1 checksum of compressed TOC (filled after TOC compression)
	// [20..):  Distribution, PackageInfo, Scripts stored verbatim (octet-stream)
	const cksumSize = 20
	var heap bytes.Buffer
	heap.Write(make([]byte, cksumSize))

	type storedFile struct {
		offset int
		size   int
		sha1   string
	}
	appendHeap := func(data []byte) storedFile {
		off := heap.Len()
		heap.Write(data)
		sum := sha1.Sum(data)
		return storedFile{
			offset: off,
			size:   len(data),
			sha1:   hex.EncodeToString(sum[:]),
		}
	}

	distF := appendHeap(distributionXML)
	pkgInfoF := appendHeap(packageInfoXML)
	scriptsF := appendHeap(scriptsGZ)

	nowStr := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	fileEntryXML := func(id int, name string, f storedFile) string {
		return fmt.Sprintf(`<file id="%d"><name>%s</name><type>file</type><mode>0644</mode><uid>0</uid><gid>0</gid><user>root</user><group>wheel</group><ctime>%s</ctime><mtime>%s</mtime><atime>%s</atime><data><length>%d</length><offset>%d</offset><size>%d</size><encoding style="application/octet-stream"/><extracted-checksum style="sha1">%s</extracted-checksum><archived-checksum style="sha1">%s</archived-checksum></data></file>`,
			id, name, nowStr, nowStr, nowStr, f.size, f.offset, f.size, f.sha1, f.sha1)
	}

	tocXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<xar><toc><creation-time>%s</creation-time><checksum style="sha1"><offset>0</offset><size>%d</size></checksum>%s<file id="2"><name>reims-provision.pkg</name><type>directory</type><mode>0755</mode><uid>0</uid><gid>0</gid><user>root</user><group>wheel</group><ctime>%s</ctime><mtime>%s</mtime><atime>%s</atime>%s%s</file></toc></xar>`,
		nowStr, cksumSize,
		fileEntryXML(1, "Distribution", distF),
		nowStr, nowStr, nowStr,
		fileEntryXML(3, "PackageInfo", pkgInfoF),
		fileEntryXML(4, "Scripts", scriptsF),
	)

	var compTOC bytes.Buffer
	zw := zlib.NewWriter(&compTOC)
	if _, err := zw.Write([]byte(tocXML)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	tocSum := sha1.Sum(compTOC.Bytes())
	heapBytes := heap.Bytes()
	copy(heapBytes[0:cksumSize], tocSum[:])

	var out bytes.Buffer
	var hdr [28]byte
	copy(hdr[0:4], "xar!")
	binary.BigEndian.PutUint16(hdr[4:6], 28)
	binary.BigEndian.PutUint16(hdr[6:8], 1)
	binary.BigEndian.PutUint64(hdr[8:16], uint64(compTOC.Len()))
	binary.BigEndian.PutUint64(hdr[16:24], uint64(len(tocXML)))
	binary.BigEndian.PutUint32(hdr[24:28], 1) // SHA-1
	out.Write(hdr[:])
	out.Write(compTOC.Bytes())
	out.Write(heapBytes)
	return out.Bytes(), nil
}
