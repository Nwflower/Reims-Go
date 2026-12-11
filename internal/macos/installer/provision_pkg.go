package installer

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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
	provisionAccountRE        = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	errProvisionSymlink       = errors.New("provisioning entry is a symbolic link")
	errProvisionStagedHandled = errors.New("staged provisioning entry already handled")
	errProvisionNotRegular    = errors.New("provisioning entry is not a regular file")
	provisionDirLocks         sync.Map
)

func lockProvisionDir(vmDir string) func() {
	key := filepath.Clean(strings.TrimSpace(vmDir))
	v, _ := provisionDirLocks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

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

// HasProvisionImage reports whether vmDir currently holds a non-empty regular REIMSPROV image.
func HasProvisionImage(vmDir string) bool {
	if strings.TrimSpace(vmDir) == "" {
		return false
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	st, err := root.Lstat(ProvisionImageFilename)
	return err == nil && st.Mode().IsRegular() && st.Size() > 0
}

func provisionMarkerExistsInRoot(root *os.Root, name string) bool {
	if root == nil {
		return false
	}
	st, err := root.Lstat(name)
	return err == nil && st.Mode().IsRegular()
}

func provisionMarkerExists(vmDir, name string) bool {
	if strings.TrimSpace(vmDir) == "" {
		return false
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	return provisionMarkerExistsInRoot(root, name)
}

func writeProvisionMarkerInRoot(root *os.Root, vmDir, name string) error {
	if root == nil {
		return errors.New("root handle is nil")
	}
	f, err := openProvisionMarkerWrite(root, vmDir, name)
	if err != nil {
		return err
	}
	_, werr := f.Write([]byte("1\n"))
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func removeProvisionMarkerInRoot(root *os.Root, name string) {
	if root == nil {
		return
	}
	_ = root.Remove(name)
}

func writeProvisionMarker(vmDir, name string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	_ = writeProvisionMarkerInRoot(root, vmDir, name)
}

func removeProvisionMarker(vmDir, name string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	removeProvisionMarkerInRoot(root, name)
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
// Windows or a Unix staged wipe was interrupted) and the next cold start must
// securely wipe it without re-attaching.
func HasProvisionWipePending(vmDir string) bool {
	return provisionMarkerExists(vmDir, provisionWipePendingFilename) || hasStaleStagedProvisionFiles(vmDir)
}

// HasUnwipedProvisionMedia reports whether vmDir still holds any regular
// provisioning image file (either the original filename or an interrupted Unix
// staged wipe file) that must not be unlinked without zero-overwriting first.
func HasUnwipedProvisionMedia(vmDir string) bool {
	return HasProvisionImage(vmDir) || hasStaleStagedProvisionFiles(vmDir)
}

// WipeStagedProvisionMedia finishes overwriting and removing any leftover Unix
// staged wipe files inside vmDir without touching ProvisionImageFilename.
func WipeStagedProvisionMedia(vmDir string) error {
	if strings.TrimSpace(vmDir) == "" {
		return nil
	}
	unlock := lockProvisionDir(vmDir)
	defer unlock()
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = root.Close() }()
	unlockRoot, err := lockProvisionRoot(root)
	if err != nil {
		return err
	}
	defer unlockRoot()
	return wipeStagedProvisionMediaLocked(root, vmDir)
}

func wipeStagedProvisionMediaLocked(root *os.Root, vmDir string) error {
	err := wipeStaleStagedProvisionFiles(root, vmDir)
	if err == nil && checkUnverifiedStagedProvisionFilesInRoot(root, vmDir) == nil {
		if st, serr := root.Lstat(ProvisionImageFilename); errors.Is(serr, os.ErrNotExist) || (serr == nil && (!st.Mode().IsRegular() || st.Size() == 0)) {
			removeProvisionMarkerInRoot(root, provisionWipePendingFilename)
		}
	}
	return err
}

// FinishPendingProvisionWipeInRoot completes any interrupted provisioning wipe
// strictly through the caller's verified directory handle before relocating or
// copying the directory. It refuses to proceed if any staged file has a
// recognized staging record whose identity cannot be verified.
func FinishPendingProvisionWipeInRoot(root *os.Root, vmDir string) (bool, error) {
	if root == nil {
		return false, errors.New("VM directory root handle is nil")
	}
	unlock := lockProvisionDir(vmDir)
	defer unlock()
	unlockRoot, err := lockProvisionRoot(root)
	if err != nil {
		return false, err
	}
	defer unlockRoot()

	if err := checkUnverifiedStagedProvisionFilesInRoot(root, vmDir); err != nil {
		return false, err
	}
	hasMarker := provisionMarkerExistsInRoot(root, provisionWipePendingFilename)
	hasStaged := hasStaleStagedProvisionFilesInRoot(root, vmDir)
	if !hasMarker && !hasStaged {
		return false, nil
	}
	if hasMarker {
		if err := secureRemoveProvisionImageLocked(root, vmDir); err != nil {
			return false, err
		}
	} else if err := wipeStagedProvisionMediaLocked(root, vmDir); err != nil {
		return false, err
	}
	if err := checkUnverifiedStagedProvisionFilesInRoot(root, vmDir); err != nil {
		return false, err
	}
	if provisionMarkerExistsInRoot(root, provisionWipePendingFilename) || hasStaleStagedProvisionFilesInRoot(root, vmDir) {
		return false, fmt.Errorf("pending provisioning wipe still remains in %s", vmDir)
	}
	return true, nil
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

func overwriteFileZeros(f *os.File, size int64) error {
	if size <= 0 {
		return nil
	}
	zeros := make([]byte, 64*1024)
	rem := size
	for rem > 0 {
		n := int64(len(zeros))
		if rem < n {
			n = rem
		}
		written, werr := f.Write(zeros[:n])
		if werr != nil {
			return fmt.Errorf("overwrite provisioning image: %w", werr)
		}
		rem -= int64(written)
	}
	if serr := f.Sync(); serr != nil {
		return fmt.Errorf("sync wiped provisioning image: %w", serr)
	}
	return nil
}

// SecureRemoveProvisionImage overwrites <vmDir>/.reims-go-provision.img with
// zeros and removes it so password hashes and per-VM tokens do not linger after
// finish_install or VM deletion. If removal fails (for example while QEMU holds
// the file open on Windows), a pending-wipe marker is written so the next cold
// start retries wiping and never re-attaches the image.
func SecureRemoveProvisionImage(vmDir string) error {
	p := ProvisionImagePath(vmDir)
	if p == "" {
		return nil
	}
	unlock := lockProvisionDir(vmDir)
	defer unlock()
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = root.Close() }()
	unlockRoot, err := lockProvisionRoot(root)
	if err != nil {
		return err
	}
	defer unlockRoot()
	return secureRemoveProvisionImageLocked(root, vmDir)
}

func secureRemoveProvisionImageLocked(root *os.Root, vmDir string) error {
	p := ProvisionImagePath(vmDir)
	removeProvisionMarkerInRoot(root, provisionStagedMarkerFilename)
	removeProvisionMarkerInRoot(root, provisionReadyMarkerFilename)

	staleErr := wipeStaleStagedProvisionFiles(root, vmDir)
	unverifiedErr := checkUnverifiedStagedProvisionFilesInRoot(root, vmDir)

	f, st, stagedName, err := openProvisionRegularForWipe(root, vmDir, ProvisionImageFilename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errProvisionStagedHandled) {
			if staleErr != nil {
				_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
				return staleErr
			}
			if unverifiedErr == nil {
				removeProvisionMarkerInRoot(root, provisionWipePendingFilename)
			}
			return nil
		}
		if errors.Is(err, errProvisionSymlink) {
			// Unlink symlinked provision image entries without following them.
			if rerr := root.Remove(ProvisionImageFilename); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
				return errors.Join(staleErr, rerr)
			}
			if staleErr != nil {
				_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
				return staleErr
			}
			if unverifiedErr == nil {
				removeProvisionMarkerInRoot(root, provisionWipePendingFilename)
			}
			return nil
		}
		_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
		if errors.Is(err, errProvisionNotRegular) {
			return errors.Join(staleErr, fmt.Errorf("refusing to wipe non-regular provisioning image %s", p))
		}
		return errors.Join(staleErr, fmt.Errorf("open provisioning image for secure wipe: %w", err))
	}

	wipeErr := overwriteFileZeros(f, st.Size())
	if wipeErr != nil {
		abortWipeProvisionFile(root, f, stagedName, ProvisionImageFilename)
		// Refuse to unlink an unwiped credential image; mark wipe-pending
		// so the next cold start retries full overwrite before deletion.
		_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
		return errors.Join(staleErr, wipeErr)
	}
	if err := removeWipedProvisionFile(root, f, st, stagedName); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
		return errors.Join(staleErr, err)
	}
	if staleErr != nil {
		_ = writeProvisionMarkerInRoot(root, vmDir, provisionWipePendingFilename)
		return staleErr
	}
	if unverifiedErr == nil {
		removeProvisionMarkerInRoot(root, provisionWipePendingFilename)
	}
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
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	return BuildProvisionDiskImageInRoot(root, vmDir, cfg)
}

// BuildProvisionDiskImageInRoot builds and publishes REIMSPROV strictly through
// the caller's already-verified directory handle without recreating or
// re-resolving vmDir by path.
func BuildProvisionDiskImageInRoot(root *os.Root, vmDir string, cfg ProvisionConfig) (string, error) {
	if root == nil {
		return "", errors.New("VM directory root handle is nil")
	}
	if strings.TrimSpace(vmDir) == "" {
		return "", errors.New("VM directory is required")
	}
	if err := ValidateProvisionConfig(&cfg); err != nil {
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
	unlock := lockProvisionDir(vmDir)
	defer unlock()
	unlockRoot, err := lockProvisionRoot(root)
	if err != nil {
		return "", err
	}
	defer unlockRoot()
	if err := BuildHFSPlusDiskImageInRoot(root, ProvisionImageFilename, ProvisionVolumeName, files); err != nil {
		return "", fmt.Errorf("build REIMSPROV image: %w", err)
	}
	removeProvisionMarkerInRoot(root, provisionWipePendingFilename)
	removeProvisionMarkerInRoot(root, provisionReadyMarkerFilename)
	_ = writeProvisionMarkerInRoot(root, vmDir, provisionStagedMarkerFilename)
	return outPath, nil
}
