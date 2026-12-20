package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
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

// PinnedOpenCoreAssets are the cached files reims-util reads when building or
// rebuilding an OpenCore boot image without rewriting OVMF (`update-opencore` /
// graphics switch).
var PinnedOpenCoreAssets = []PinnedAsset{
	OpenCoreReleaseAsset,
	OcBinaryDataAsset,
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

// ImportCachedAsset verifies that srcPath already is the pinned asset and copies
// it into the cache slot EnsureCachedAsset downloads into, so a create can
// proceed on a network that cannot reach GitHub when the user has the resource
// package at hand. The pinned digest is required because reims-util validates
// the cached file against it and would otherwise download it again.
func ImportCachedAsset(xdgCacheDir string, asset PinnedAsset, srcPath string) error {
	cacheRoot := strings.TrimSpace(xdgCacheDir)
	if cacheRoot == "" {
		return fmt.Errorf("the data directory cache is required to import %s", asset.Name)
	}
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return fmt.Errorf("no file was selected to import %s", asset.Name)
	}
	got, err := hashRegularFile(srcPath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, asset.SHA256) {
		return fmt.Errorf("%s is not the expected %s: SHA-256 is %s, want %s", filepath.Base(srcPath), asset.Name, got, asset.SHA256)
	}

	cacheDir := filepath.Join(cacheRoot, "reims-util")
	dest := filepath.Join(cacheDir, asset.Name)
	if ok, _ := fileMatchesSHA256(dest, asset.SHA256); ok {
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := os.CreateTemp(cacheDir, asset.Name+".*.part")
	if err != nil {
		return err
	}
	part := out.Name()
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		_ = os.Remove(part)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(part)
		return err
	}
	for delay := 5 * time.Millisecond; ; delay *= 2 {
		err := os.Rename(part, dest)
		if err == nil {
			return nil
		}
		if ok, _ := fileMatchesSHA256(dest, asset.SHA256); ok {
			_ = os.Remove(part)
			return nil
		}
		if runtime.GOOS != "windows" || !errors.Is(err, os.ErrPermission) || delay > 80*time.Millisecond {
			_ = os.Remove(part)
			return err
		}
		time.Sleep(delay)
	}
}

// ImportPinnedAsset stores srcPath under the pinned asset whose SHA-256 it
// matches and reports which asset it was, so the caller can tell the user what
// is now cached.
func ImportPinnedAsset(xdgCacheDir, srcPath string, assets []PinnedAsset) (PinnedAsset, error) {
	got, err := hashRegularFile(strings.TrimSpace(srcPath))
	if err != nil {
		return PinnedAsset{}, err
	}
	names := make([]string, 0, len(assets))
	for _, asset := range assets {
		names = append(names, asset.Name)
		if !strings.EqualFold(got, asset.SHA256) {
			continue
		}
		if err := ImportCachedAsset(xdgCacheDir, asset, srcPath); err != nil {
			return PinnedAsset{}, err
		}
		return asset, nil
	}
	return PinnedAsset{}, fmt.Errorf("%s is not one of the pinned OpenCore packages (%s)", filepath.Base(srcPath), strings.Join(names, ", "))
}

// MissingCachedAssets names the assets whose cache file is absent or does not
// match the pinned SHA-256, so a caller can report what still has to be imported
// or downloaded before a create can work offline.
func MissingCachedAssets(xdgCacheDir string, assets []PinnedAsset) []string {
	cacheRoot := strings.TrimSpace(xdgCacheDir)
	var missing []string
	for _, asset := range assets {
		if cacheRoot != "" {
			if ok, _ := fileMatchesSHA256(filepath.Join(cacheRoot, "reims-util", asset.Name), asset.SHA256); ok {
				continue
			}
		}
		missing = append(missing, asset.Name)
	}
	return missing
}

// hashRegularFile returns the SHA-256 of a nonempty regular file.
func hashRegularFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("%s is not a nonempty file", path)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
