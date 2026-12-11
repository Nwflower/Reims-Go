package installer

import (
	"bytes"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
	return strings.TrimSpace(vmDir) != "" && provisionFileSize(vmDir, ProvisionImageFilename) > 0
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

	resolvedDir, err := ResolveProvisionDirectory(vmDir)
	if err != nil {
		return "", fmt.Errorf("resolve VM directory for provisioning image: %w", err)
	}
	err = withProvisionStateLock(resolvedDir, func() error {
		if err := BuildHFSPlusDiskImage(ProvisionImagePath(resolvedDir), ProvisionVolumeName, files); err != nil {
			return fmt.Errorf("build REIMSPROV image: %w", err)
		}
		removeProvisionMarker(resolvedDir, provisionWipePendingFilename)
		ClearProvisionReadyMarker(resolvedDir)
		writeProvisionMarker(resolvedDir, provisionStagedMarkerFilename)
		return nil
	})
	if err != nil {
		return "", err
	}
	return ProvisionImagePath(vmDir), nil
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
