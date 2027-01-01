package installer

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
)

// PinnedAsset describes a file that upstream `reims-util` caches under
// `$XDG_CACHE_HOME/reims-util/<Name>` and verifies by SHA-256 before
// downloading (reims-util 3c6d7c49 / 7867384 src/cache.rs:20-51).
type PinnedAsset struct {
	Name   string
	URL    string
	URLs   []string
	SHA256 string
	Step   string
}

func (a PinnedAsset) sourceURLs() []string {
	if len(a.URLs) > 0 {
		out := make([]string, 0, len(a.URLs))
		for _, raw := range a.URLs {
			if u := strings.TrimSpace(raw); u != "" {
				out = append(out, u)
			}
		}
		return out
	}
	if u := strings.TrimSpace(a.URL); u != "" {
		return []string{u}
	}
	return nil
}

// OpenCoreReleaseAsset matches upstream reims-util 0.1.0 (7867384..3c6d7c49,
// src/opencore/mod.rs:20-27). Pre-fetching it through Go's netproxy honors
// Windows system root certificates, OS proxy settings, and optional GitHub
// China mirror acceleration instead of relying on reims-util's bundled
// webpki-roots.
var OpenCoreReleaseAsset = PinnedAsset{
	Name:   "OpenCore-1.0.8-RELEASE.zip",
	URL:    "https://github.com/acidanthera/OpenCorePkg/releases/download/1.0.8/OpenCore-1.0.8-RELEASE.zip",
	SHA256: "2011e8b7216ecb2645d97ea710df965947edd406846e92050b9bc4190be6d27b",
	Step:   "downloading OpenCore 1.0.8",
}

// OcBinaryDataAsset matches upstream reims-util 0.1.0 (7867384..3c6d7c49,
// src/opencore/mod.rs:30-37). GitHub's `/archive/<commit>.zip` ignores Range
// requests (always answering HTTP 200 without Content-Length), which interacts
// with reims-util's 180s SEGMENT_BUDGET (src/http.rs:27) to silently truncate
// and restart from 0 every 3 minutes on slow connections. Pre-fetching it via
// Go's netproxy also honors Windows system root certificates, OS proxy
// settings, and optional GitHub China mirror acceleration while keeping exact
// SHA-256 verification.
var OcBinaryDataAsset = PinnedAsset{
	Name:   "OcBinaryData-32500d5e3313f11cad00351ba1c6f9a4aa6cb0f7.zip",
	URL:    "https://github.com/acidanthera/OcBinaryData/archive/32500d5e3313f11cad00351ba1c6f9a4aa6cb0f7.zip",
	SHA256: "1ced15b42352a3a6c1b76ca95951f337fa79899acfb4ed80f329191716623741",
	Step:   "downloading OpenCore's picker icons and boot chime",
}

// OVMFPackageAsset matches upstream reims-util 0.1.0 (7867384..3c6d7c49,
// src/ovmf.rs:19-28) with the same primary archive and Umea mirror fallback.
var OVMFPackageAsset = PinnedAsset{
	Name: "edk2-ovmf-202608-1-any.pkg.tar.zst",
	URLs: []string{
		"https://archive.archlinux.org/packages/e/edk2-ovmf/edk2-ovmf-202608-1-any.pkg.tar.zst",
		"https://umea.archive.pkgbuild.com/packages/e/edk2-ovmf/edk2-ovmf-202608-1-any.pkg.tar.zst",
	},
	SHA256: "bee34c6036ebd0e96562b7330d2d3ddf75e240cfc44a6d506a5ccb6390eafb91",
	Step:   "downloading OVMF (Arch Linux's edk2-ovmf 202608-1)",
}

// LiluReleaseAsset is the pinned official Acidanthera Lilu 1.7.3 release
// required as the base kext loader before VirtualSMC and guest graphics kexts.
var LiluReleaseAsset = PinnedAsset{
	Name:   "Lilu-1.7.3-RELEASE.zip",
	URL:    "https://github.com/acidanthera/Lilu/releases/download/1.7.3/Lilu-1.7.3-RELEASE.zip",
	SHA256: "bdc7e621668390b032997231a9793d44aec95c7d147e3639659aa0c7d55381d5",
	Step:   "downloading Acidanthera Lilu 1.7.3",
}

// VirtualSMCReleaseAsset is the pinned official Acidanthera VirtualSMC 1.3.9
// release used to emulate Apple SMC cleanly inside macOS guests.
var VirtualSMCReleaseAsset = PinnedAsset{
	Name:   "VirtualSMC-1.3.9-RELEASE.zip",
	URL:    "https://github.com/acidanthera/VirtualSMC/releases/download/1.3.9/VirtualSMC-1.3.9-RELEASE.zip",
	SHA256: "977951fb7437b7ff3abf9f51a51a9ce305812282f78ee7f01faa36556c33ed3c",
	Step:   "downloading Acidanthera VirtualSMC 1.3.9",
}

// PinnedKextAssets are the pinned Acidanthera core kext releases cached for
// native OpenCore assembly and VirtualSMC upgrades.
var PinnedKextAssets = []PinnedAsset{
	LiluReleaseAsset,
	VirtualSMCReleaseAsset,
}

// PinnedOpenCoreAssets are the cached files reims-util reads when building or
// rebuilding an OpenCore boot image without rewriting OVMF (`update-opencore` /
// graphics switch).
var PinnedOpenCoreAssets = []PinnedAsset{
	OpenCoreReleaseAsset,
	OcBinaryDataAsset,
}

// PinnedNativeOpenCoreAssets are all pinned archives needed by the pure-Go
// OpenCore ESP builder (OpenCore, OcBinaryData, Lilu, and VirtualSMC).
var PinnedNativeOpenCoreAssets = []PinnedAsset{
	OpenCoreReleaseAsset,
	OcBinaryDataAsset,
	LiluReleaseAsset,
	VirtualSMCReleaseAsset,
}

// PinnedBootAssets are all cached files reims-util fetches when creating an
// x86-64 macOS VM (OpenCore release, OcBinaryData resources, and OVMF).
var PinnedBootAssets = []PinnedAsset{
	OpenCoreReleaseAsset,
	OcBinaryDataAsset,
	OVMFPackageAsset,
}

// knownPinnedUtilCommits are reims-util 0.1.0 commits verified to use the
// pinned assets above when a manifest omits util_version.
var knownPinnedUtilCommits = []string{
	"7867384",
	"3c6d7c4",
	"92ec95f",
}

// ShouldPrefetchBootAssets returns true when the installed runtime uses
// reims-util 0.1.0 (whose pinned OpenCore, OcBinaryData, and OVMF archives
// match PinnedBootAssets). When utilVersion is present it takes precedence so
// newer 0.1.0 commits (such as 3c6d7c49) keep pre-fetching while future 0.2.0+
// releases opt out automatically.
func ShouldPrefetchBootAssets(utilCommit, utilVersion string) bool {
	if v := strings.TrimSpace(utilVersion); v != "" {
		return hasExactVersionToken(v, "0.1.0")
	}
	c := strings.ToLower(strings.TrimSpace(utilCommit))
	for _, prefix := range knownPinnedUtilCommits {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func hasExactVersionToken(raw, want string) bool {
	for _, tok := range strings.Fields(raw) {
		if tok == want || strings.EqualFold(tok, "v"+want) {
			return true
		}
	}
	return false
}

// EnsureCachedAssets ensures every pinned asset in assets is present under
// `<xdgCacheDir>/reims-util/` with matching SHA-256. A non-cancellation error
// on one asset does not block caching the remaining assets.
func EnsureCachedAssets(ctx context.Context, xdgCacheDir string, assets []PinnedAsset, client *http.Client, onUpdate func(Update)) error {
	if strings.TrimSpace(xdgCacheDir) == "" || len(assets) == 0 {
		return nil
	}
	if client == nil {
		client = netproxy.NewIdleHTTPClient(60 * time.Second)
		defer client.CloseIdleConnections()
	}
	var errs []error
	for _, asset := range assets {
		if err := EnsureCachedAsset(ctx, xdgCacheDir, asset, client, onUpdate); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if errors.Is(err, context.Canceled) {
				return err
			}
			errs = append(errs, fmt.Errorf("%s: %w", asset.Name, err))
		}
	}
	return errors.Join(errs...)
}

// EnsureCachedAsset verifies that `<xdgCacheDir>/reims-util/<asset.Name>`
// exists with the expected SHA-256, downloading it via HTTP with a per-read
// idle timeout (instead of a total-body timeout) if missing or corrupt.
func EnsureCachedAsset(ctx context.Context, xdgCacheDir string, asset PinnedAsset, client *http.Client, onUpdate func(Update)) error {
	if strings.TrimSpace(xdgCacheDir) == "" {
		return nil
	}
	cacheDir := filepath.Join(xdgCacheDir, "reims-util")
	dest := filepath.Join(cacheDir, asset.Name)
	if ok, _ := fileMatchesSHA256(dest, asset.SHA256); ok {
		return nil
	}
	urls := asset.sourceURLs()
	if len(urls) == 0 {
		return fmt.Errorf("%s has no download URL", asset.Name)
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	if client == nil {
		client = netproxy.NewIdleHTTPClient(60 * time.Second)
		defer client.CloseIdleConnections()
	}
	if onUpdate != nil {
		onUpdate(Update{Kind: KindStep, Message: asset.Step, Percent: -1})
	}

	var errs []error
	for _, rawURL := range urls {
		err := downloadPinnedURL(ctx, client, rawURL, cacheDir, dest, asset, onUpdate)
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func downloadPinnedURL(ctx context.Context, client *http.Client, rawURL, cacheDir, dest string, asset PinnedAsset, onUpdate func(Update)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "reims-go")

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered HTTP %d", rawURL, resp.StatusCode)
	}

	f, err := os.CreateTemp(cacheDir, asset.Name+".*.part")
	if err != nil {
		return err
	}
	part := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(part)
	}

	h := sha256.New()
	total := resp.ContentLength
	if total < 0 {
		total = 0
	}
	buf := make([]byte, 64*1024)
	var done int64
	for {
		if err := ctx.Err(); err != nil {
			cleanup()
			return err
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				cleanup()
				return werr
			}
			_, _ = h.Write(buf[:n])
			done += int64(n)
			if onUpdate != nil {
				onUpdate(Update{
					Kind:    KindProgress,
					Step:    asset.Step,
					Done:    done,
					Total:   total,
					Percent: percentOf(done, total),
				})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			cleanup()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(part)
		return err
	}

	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, asset.SHA256) {
		_ = os.Remove(part)
		return fmt.Errorf("%s SHA-256 mismatch: got %s, want %s", asset.Name, got, asset.SHA256)
	}
	if ok, _ := fileMatchesSHA256(dest, asset.SHA256); ok {
		_ = os.Remove(part)
		return nil
	}
	// Never unlink a concurrent prefetch's result. On Windows a competing
	// rename can also briefly deny access to the destination for verification.
	for delay := 5 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(part, dest)
		if err == nil {
			break
		}
		if ok, _ := fileMatchesSHA256(dest, asset.SHA256); ok {
			_ = os.Remove(part)
			return nil
		}
		if runtime.GOOS != "windows" || !errors.Is(err, os.ErrPermission) || delay > 80*time.Millisecond {
			_ = os.Remove(part)
			return err
		}
		select {
		case <-ctx.Done():
			_ = os.Remove(part)
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	_ = os.Remove(dest + ".part")
	return nil
}

func fileMatchesSHA256(path, want string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want), nil
}

// ExtractedKextCache describes extracted Acidanthera Lilu and VirtualSMC kext
// bundles and their preserved upstream LICENSE files in the local cache.
type ExtractedKextCache struct {
	LiluKextDir           string
	VirtualSMCKextDir     string
	LiluLicensePath       string
	VirtualSMCLicensePath string
}

// OpenCoreCachedArchives holds the verified local cache paths for all pinned
// archives and extracted core kexts needed by native OpenCore builds.
type OpenCoreCachedArchives struct {
	OpenCoreZip   string
	BinaryDataZip string
	LiluZip       string
	VirtualSMCZip string
	Kexts         ExtractedKextCache
}

// OpenCoreAssetCache manages SHA-256 verified downloads, offline cache reuse,
// and safe extraction of pinned OpenCore, OcBinaryData, Lilu, and VirtualSMC
// archives under `<XDGCacheDir>/reims-util`.
type OpenCoreAssetCache struct {
	XDGCacheDir     string
	Client          *http.Client
	OnUpdate        func(Update)
	OpenCoreAsset   PinnedAsset
	BinaryDataAsset PinnedAsset
	LiluAsset       PinnedAsset
	VirtualSMCAsset PinnedAsset
}

func (c *OpenCoreAssetCache) resolveAsset(override, fallback PinnedAsset) PinnedAsset {
	if strings.TrimSpace(override.Name) != "" {
		return override
	}
	return fallback
}

// ArchivePath returns the local cached archive path for asset.
func (c *OpenCoreAssetCache) ArchivePath(asset PinnedAsset) string {
	return filepath.Join(c.XDGCacheDir, "reims-util", asset.Name)
}

// EnsureKexts verifies (or downloads) the pinned Lilu and VirtualSMC archives
// and extracts their `.kext` bundles plus upstream LICENSE files into an
// offline-reusable cache directory.
func (c *OpenCoreAssetCache) EnsureKexts(ctx context.Context) (ExtractedKextCache, error) {
	if strings.TrimSpace(c.XDGCacheDir) == "" {
		return ExtractedKextCache{}, errors.New("XDG cache directory is empty")
	}
	liluAsset := c.resolveAsset(c.LiluAsset, LiluReleaseAsset)
	vsmcAsset := c.resolveAsset(c.VirtualSMCAsset, VirtualSMCReleaseAsset)

	if err := EnsureCachedAsset(ctx, c.XDGCacheDir, liluAsset, c.Client, c.OnUpdate); err != nil {
		return ExtractedKextCache{}, fmt.Errorf("cache %s: %w", liluAsset.Name, err)
	}
	if err := EnsureCachedAsset(ctx, c.XDGCacheDir, vsmcAsset, c.Client, c.OnUpdate); err != nil {
		return ExtractedKextCache{}, fmt.Errorf("cache %s: %w", vsmcAsset.Name, err)
	}

	liluKext, liluLic, err := extractPinnedKextBundle(ctx, c.XDGCacheDir, liluAsset, "Lilu.kext")
	if err != nil {
		return ExtractedKextCache{}, fmt.Errorf("extract %s: %w", liluAsset.Name, err)
	}
	vsmcKext, vsmcLic, err := extractPinnedKextBundle(ctx, c.XDGCacheDir, vsmcAsset, "VirtualSMC.kext")
	if err != nil {
		return ExtractedKextCache{}, fmt.Errorf("extract %s: %w", vsmcAsset.Name, err)
	}
	return ExtractedKextCache{
		LiluKextDir:           liluKext,
		VirtualSMCKextDir:     vsmcKext,
		LiluLicensePath:       liluLic,
		VirtualSMCLicensePath: vsmcLic,
	}, nil
}

// EnsureOpenCoreAssets verifies (or downloads) OpenCore, OcBinaryData, Lilu,
// and VirtualSMC archives and extracts the core kext bundles with licenses.
func (c *OpenCoreAssetCache) EnsureOpenCoreAssets(ctx context.Context) (OpenCoreCachedArchives, error) {
	if strings.TrimSpace(c.XDGCacheDir) == "" {
		return OpenCoreCachedArchives{}, errors.New("XDG cache directory is empty")
	}
	ocAsset := c.resolveAsset(c.OpenCoreAsset, OpenCoreReleaseAsset)
	resAsset := c.resolveAsset(c.BinaryDataAsset, OcBinaryDataAsset)
	liluAsset := c.resolveAsset(c.LiluAsset, LiluReleaseAsset)
	vsmcAsset := c.resolveAsset(c.VirtualSMCAsset, VirtualSMCReleaseAsset)

	for _, asset := range []PinnedAsset{ocAsset, resAsset} {
		if err := EnsureCachedAsset(ctx, c.XDGCacheDir, asset, c.Client, c.OnUpdate); err != nil {
			return OpenCoreCachedArchives{}, fmt.Errorf("cache %s: %w", asset.Name, err)
		}
	}
	kexts, err := c.EnsureKexts(ctx)
	if err != nil {
		return OpenCoreCachedArchives{}, err
	}
	return OpenCoreCachedArchives{
		OpenCoreZip:   c.ArchivePath(ocAsset),
		BinaryDataZip: c.ArchivePath(resAsset),
		LiluZip:       c.ArchivePath(liluAsset),
		VirtualSMCZip: c.ArchivePath(vsmcAsset),
		Kexts:         kexts,
	}, nil
}

const maxExtractedKextFileBytes = 64 << 20

func extractPinnedKextBundle(ctx context.Context, xdgCacheDir string, asset PinnedAsset, bundleName string) (kextDir, licensePath string, err error) {
	cacheDir := filepath.Join(xdgCacheDir, "reims-util")
	zipPath := filepath.Join(cacheDir, asset.Name)
	if ok, verifyErr := fileMatchesSHA256(zipPath, asset.SHA256); verifyErr != nil || !ok {
		return "", "", fmt.Errorf("cached archive %s failed SHA-256 verification", asset.Name)
	}

	stem := strings.TrimSuffix(asset.Name, filepath.Ext(asset.Name))
	hashTag := strings.ToLower(strings.TrimSpace(asset.SHA256))
	if len(hashTag) > 12 {
		hashTag = hashTag[:12]
	}
	extractRoot := filepath.Join(cacheDir, "extracted")
	destDir := filepath.Join(extractRoot, stem+"-"+hashTag)

	if kDir, lPath, ok := checkExtractedKextDir(destDir, bundleName); ok {
		return kDir, lPath, nil
	}

	if err := os.MkdirAll(extractRoot, 0o755); err != nil {
		return "", "", err
	}
	stageDir, err := os.MkdirTemp(extractRoot, stem+".*.stage")
	if err != nil {
		return "", "", err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := extractKextAndLicensesFromZip(ctx, zipPath, stageDir, bundleName); err != nil {
		return "", "", err
	}
	if _, _, ok := checkExtractedKextDir(stageDir, bundleName); !ok {
		return "", "", fmt.Errorf("archive %s missing %s/Contents/Info.plist", asset.Name, bundleName)
	}

	if err := commitExtractedDir(ctx, stageDir, destDir, bundleName); err != nil {
		return "", "", err
	}
	cleanupStage = false
	kDir, lPath, ok := checkExtractedKextDir(destDir, bundleName)
	if !ok {
		return "", "", fmt.Errorf("extracted cache %s incomplete", destDir)
	}
	return kDir, lPath, nil
}

func commitExtractedDir(ctx context.Context, stageDir, destDir, bundleName string) error {
	for delay := 5 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(stageDir, destDir)
		if err == nil {
			return nil
		}
		if _, _, ok := checkExtractedKextDir(destDir, bundleName); ok {
			_ = os.RemoveAll(stageDir)
			return nil
		}
		if runtime.GOOS != "windows" || (!errors.Is(err, os.ErrPermission) && !errors.Is(err, os.ErrExist)) || delay > 80*time.Millisecond {
			if _, _, ok := checkExtractedKextDir(destDir, bundleName); ok {
				_ = os.RemoveAll(stageDir)
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func checkExtractedKextDir(dir, bundleName string) (kextDir, licensePath string, ok bool) {
	kDir := filepath.Join(dir, bundleName)
	infoPlist := filepath.Join(kDir, "Contents", "Info.plist")
	st, err := os.Stat(infoPlist)
	if err != nil || st.IsDir() {
		return "", "", false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return kDir, "", true
	}
	for _, e := range entries {
		if !e.IsDir() && isLicenseFileName(e.Name()) {
			return kDir, filepath.Join(dir, e.Name()), true
		}
	}
	return kDir, "", true
}

func isLicenseFileName(base string) bool {
	upper := strings.ToUpper(strings.TrimSpace(base))
	return upper == "LICENSE" ||
		strings.HasPrefix(upper, "LICENSE.") ||
		strings.HasPrefix(upper, "LICENSE-") ||
		upper == "COPYING" ||
		strings.HasPrefix(upper, "COPYING.")
}

func extractKextAndLicensesFromZip(ctx context.Context, zipPath, stageDir, bundleName string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	bundleLower := strings.ToLower(bundleName)
	var extractedBundle bool
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		if clean == "." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
			return fmt.Errorf("unsafe zip entry path %q", f.Name)
		}
		parts := strings.Split(clean, "/")
		if hasDotPathSegment(parts) {
			continue
		}

		// Match `<any-prefix>/<bundleName>/...` (skipping macOS resource forks / __MACOSX).
		if strings.EqualFold(parts[0], "__MACOSX") {
			continue
		}
		if idx := findBundleSegment(parts, bundleLower); idx >= 0 && idx+1 < len(parts) {
			rel := filepath.Join(append([]string{bundleName}, parts[idx+1:]...)...)
			if err := writeZipEntryToFile(f, filepath.Join(stageDir, rel)); err != nil {
				return err
			}
			extractedBundle = true
			continue
		}

		// Retain upstream LICENSE files (top-level or under Docs/ etc.).
		base := parts[len(parts)-1]
		if isLicenseFileName(base) {
			dstName := base
			if len(parts) > 1 {
				dstPath := filepath.Join(stageDir, dstName)
				if _, statErr := os.Stat(dstPath); statErr == nil {
					dstName = strings.Join(parts, "_")
				}
			}
			if err := writeZipEntryToFile(f, filepath.Join(stageDir, dstName)); err != nil {
				return err
			}
		}
	}
	if !extractedBundle {
		return fmt.Errorf("archive does not contain %s", bundleName)
	}
	return nil
}

func findBundleSegment(parts []string, bundleLower string) int {
	for i, seg := range parts {
		if strings.ToLower(seg) == bundleLower {
			return i
		}
	}
	return -1
}

func hasDotPathSegment(parts []string) bool {
	for _, seg := range parts {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

func writeZipEntryToFile(f *zip.File, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	limited := io.LimitReader(rc, maxExtractedKextFileBytes+1)
	n, err := io.Copy(out, limited)
	if err != nil {
		_ = out.Close()
		return err
	}
	if n > maxExtractedKextFileBytes {
		_ = out.Close()
		return fmt.Errorf("zip entry %q exceeds %d bytes", f.Name, maxExtractedKextFileBytes)
	}
	return out.Close()
}
