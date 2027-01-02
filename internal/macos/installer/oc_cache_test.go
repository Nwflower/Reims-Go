package installer

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
)

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestEnsureCachedAssetDownloadsChunkedAndSkipsWhenCached(t *testing.T) {
	payload := []byte(strings.Repeat("opencore-binary-data-", 512))
	wantHash := sha256HexBytes(payload)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		// Mimic GitHub codeload: HTTP 200 without Content-Length (chunked).
		flusher, _ := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		mid := len(payload) / 2
		_, _ = w.Write(payload[:mid])
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write(payload[mid:])
	}))
	defer srv.Close()

	cacheRoot := t.TempDir()
	asset := PinnedAsset{
		Name:   "OcBinaryData-test.zip",
		URL:    srv.URL + "/archive.zip",
		SHA256: wantHash,
		Step:   "downloading OpenCore's picker icons and boot chime",
	}

	var updates []Update
	if err := EnsureCachedAsset(context.Background(), cacheRoot, asset, srv.Client(), func(u Update) {
		updates = append(updates, u)
	}); err != nil {
		t.Fatalf("EnsureCachedAsset failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP hit, got %d", hits.Load())
	}
	dest := filepath.Join(cacheRoot, "reims-util", asset.Name)
	gotBytes, err := os.ReadFile(dest)
	if err != nil || string(gotBytes) != string(payload) {
		t.Fatalf("cached file mismatch: err=%v len=%d", err, len(gotBytes))
	}
	if len(updates) < 2 {
		t.Fatalf("expected step + progress updates, got %d", len(updates))
	}

	// Second call must hit cache without another HTTP request.
	if err := EnsureCachedAsset(context.Background(), cacheRoot, asset, srv.Client(), nil); err != nil {
		t.Fatalf("second EnsureCachedAsset failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cache hit with 0 extra requests, total hits=%d", hits.Load())
	}
}

func TestEnsureCachedAssetRejectsWrongHash(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("corrupted"))
	}))
	defer srv.Close()

	cacheRoot := t.TempDir()
	asset := PinnedAsset{
		Name:   "OcBinaryData-bad.zip",
		URL:    srv.URL,
		SHA256: strings.Repeat("0", 64),
		Step:   "downloading",
	}
	if err := EnsureCachedAsset(context.Background(), cacheRoot, asset, srv.Client(), nil); err == nil {
		t.Fatalf("expected hash mismatch error")
	}
	cacheDir := filepath.Join(cacheRoot, "reims-util")
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("read cache dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no leftover files in cache dir, found %d", len(entries))
	}
}

func TestEnsureCachedAssetFallsBackAcrossMultipleURLs(t *testing.T) {
	payload := []byte("valid-ovmf-archive-bytes")
	wantHash := sha256HexBytes(payload)

	var primaryHits, mirrorHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			primaryHits.Add(1)
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		case "/bad-hash":
			primaryHits.Add(1)
			_, _ = w.Write([]byte("corrupt-primary"))
		case "/mirror":
			mirrorHits.Add(1)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheRoot := t.TempDir()
	asset := PinnedAsset{
		Name:   "edk2-ovmf-test.pkg.tar.zst",
		URLs:   []string{srv.URL + "/primary", srv.URL + "/bad-hash", srv.URL + "/mirror"},
		SHA256: wantHash,
		Step:   "downloading OVMF",
	}
	if err := EnsureCachedAsset(context.Background(), cacheRoot, asset, srv.Client(), nil); err != nil {
		t.Fatalf("EnsureCachedAsset failover failed: %v", err)
	}
	if primaryHits.Load() != 2 || mirrorHits.Load() != 1 {
		t.Fatalf("unexpected hit counts: primary=%d mirror=%d", primaryHits.Load(), mirrorHits.Load())
	}
	got, err := os.ReadFile(filepath.Join(cacheRoot, "reims-util", asset.Name))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("cached file mismatch: err=%v got=%q", err, string(got))
	}
}

func TestEnsureCachedAssetStopsFailoverOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mirrorHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/primary" {
			cancel()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial"))
			return
		}
		mirrorHits.Add(1)
		_, _ = w.Write([]byte("mirror"))
	}))
	defer srv.Close()

	asset := PinnedAsset{
		Name:   "cancel-test.zip",
		URLs:   []string{srv.URL + "/primary", srv.URL + "/mirror"},
		SHA256: sha256HexBytes([]byte("mirror")),
		Step:   "downloading",
	}
	err := EnsureCachedAsset(ctx, t.TempDir(), asset, srv.Client(), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if mirrorHits.Load() != 0 {
		t.Fatalf("mirror must not be queried after context cancellation, hits=%d", mirrorHits.Load())
	}
}

func TestEnsureCachedAssetsContinuesAfterSingleFailure(t *testing.T) {
	okA := []byte("opencore-release-bytes")
	okB := []byte("ovmf-package-bytes")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fail":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/a":
			_, _ = w.Write(okA)
		case "/b":
			_, _ = w.Write(okB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheRoot := t.TempDir()
	assets := []PinnedAsset{
		{Name: "broken.zip", URL: srv.URL + "/fail", SHA256: strings.Repeat("1", 64), Step: "broken"},
		{Name: "a.zip", URL: srv.URL + "/a", SHA256: sha256HexBytes(okA), Step: "a"},
		{Name: "b.zip", URL: srv.URL + "/b", SHA256: sha256HexBytes(okB), Step: "b"},
	}

	err := EnsureCachedAssets(context.Background(), cacheRoot, assets, srv.Client(), nil)
	if err == nil || !strings.Contains(err.Error(), "broken.zip") {
		t.Fatalf("expected error mentioning broken.zip, got %v", err)
	}
	for name, want := range map[string][]byte{"a.zip": okA, "b.zip": okB} {
		got, rerr := os.ReadFile(filepath.Join(cacheRoot, "reims-util", name))
		if rerr != nil || string(got) != string(want) {
			t.Fatalf("expected %s to still be cached after earlier asset failed: err=%v got=%q", name, rerr, string(got))
		}
	}
}

func TestShouldPrefetchBootAssets(t *testing.T) {
	cases := []struct {
		name        string
		utilCommit  string
		utilVersion string
		want        bool
	}{
		{"pinned commit 7867384 with 0.1.0", "7867384abcdef", "reims-util 0.1.0", true},
		{"newer 0.1.0 commit 3c6d7c49", "3c6d7c49c2382133a6c3897357bb12cbacdc4a6d", "reims-util 0.1.0", true},
		{"upstream 0.1.0 commit 92ec95f", "92ec95f000000", "reims-util 0.1.0", true},
		{"any future 0.1.0 commit", "deadbeef1234", "reims-util 0.1.0", true},
		{"schema-1 version only", "", "reims-util 0.1.0", true},
		{"commit-only fallback 7867384", "7867384abcdef", "", true},
		{"commit-only fallback 3c6d7c49", "3c6d7c49abcdef", "", true},
		{"newer 0.2.0 opts out", "deadbeef1234", "reims-util 0.2.0", false},
		{"version 0.2.0 overrides old commit", "7867384abcdef", "reims-util 0.2.0", false},
		{"substring 10.1.0 must not match", "deadbeef1234", "reims-util 10.1.0", false},
		{"prerelease token must not match", "deadbeef1234", "reims-util 0.1.0-rc1", false},
		{"unknown commit without version", "deadbeef1234", "", false},
		{"empty metadata", "", "", false},
	}
	for _, tc := range cases {
		if got := ShouldPrefetchBootAssets(tc.utilCommit, tc.utilVersion); got != tc.want {
			t.Errorf("%s: ShouldPrefetchBootAssets(%q, %q) = %v, want %v", tc.name, tc.utilCommit, tc.utilVersion, got, tc.want)
		}
	}
}

func TestPinnedBootAssetsMetadataAndMirrorCompatibility(t *testing.T) {
	if len(PinnedBootAssets) != 3 {
		t.Fatalf("len(PinnedBootAssets) = %d, want 3", len(PinnedBootAssets))
	}
	if len(PinnedOpenCoreAssets) != 2 {
		t.Fatalf("len(PinnedOpenCoreAssets) = %d, want 2", len(PinnedOpenCoreAssets))
	}
	mirror := netproxy.GitHubMirrorConfig{Enabled: true, URL: netproxy.DefaultGitHubMirrorURL}
	for _, asset := range PinnedBootAssets {
		if asset.Name == "" || len(asset.SHA256) != 64 {
			t.Fatalf("invalid asset metadata: %+v", asset)
		}
		urls := asset.sourceURLs()
		if len(urls) == 0 {
			t.Fatalf("asset %s has no source URLs", asset.Name)
		}
		if strings.HasPrefix(urls[0], "https://github.com/") {
			rewritten := netproxy.RewriteGitHubURLWith(mirror, urls[0])
			if rewritten == urls[0] || !strings.HasPrefix(rewritten, netproxy.DefaultGitHubMirrorURL+"/") {
				t.Fatalf("GitHub asset %s did not rewrite through mirror: %s", asset.Name, rewritten)
			}
		}
	}
}

func TestEnsureCachedAssetStopsFailoverOnDeadlineExceeded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	var mirrorHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/primary" {
			<-r.Context().Done()
			return
		}
		mirrorHits.Add(1)
		_, _ = w.Write([]byte("mirror"))
	}))
	defer srv.Close()

	asset := PinnedAsset{
		Name:   "deadline-test.zip",
		URLs:   []string{srv.URL + "/primary", srv.URL + "/mirror"},
		SHA256: sha256HexBytes([]byte("mirror")),
		Step:   "downloading",
	}
	err := EnsureCachedAsset(ctx, t.TempDir(), asset, srv.Client(), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("deadline error must not be reported as context.Canceled: %v", err)
	}
	if mirrorHits.Load() != 0 {
		t.Fatalf("mirror must not be queried after deadline exceeded, hits=%d", mirrorHits.Load())
	}
}

func TestEnsureCachedAssetConcurrentPrefetchSucceeds(t *testing.T) {
	payload := []byte(strings.Repeat("concurrent-boot-asset-", 256))
	wantHash := sha256HexBytes(payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cacheRoot := t.TempDir()
	asset := PinnedAsset{
		Name:   "OpenCore-concurrent.zip",
		URL:    srv.URL + "/oc.zip",
		SHA256: wantHash,
		Step:   "downloading OpenCore",
	}

	const workers = 4
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			errs[idx] = EnsureCachedAsset(context.Background(), cacheRoot, asset, srv.Client(), nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}

	cacheDir := filepath.Join(cacheRoot, "reims-util")
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("read cache dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != asset.Name {
		t.Fatalf("expected only %s in cache dir, got %v", asset.Name, entries)
	}
	got, err := os.ReadFile(filepath.Join(cacheDir, asset.Name))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("cached file mismatch: err=%v len=%d", err, len(got))
	}
}

func makeZipBytes(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestPinnedLiluAndVirtualSMCAssetMetadata(t *testing.T) {
	if LiluReleaseAsset.Name != "Lilu-1.7.3-RELEASE.zip" {
		t.Fatalf("LiluReleaseAsset.Name = %q", LiluReleaseAsset.Name)
	}
	if LiluReleaseAsset.URL != "https://github.com/acidanthera/Lilu/releases/download/1.7.3/Lilu-1.7.3-RELEASE.zip" {
		t.Fatalf("LiluReleaseAsset.URL = %q", LiluReleaseAsset.URL)
	}
	if !strings.EqualFold(LiluReleaseAsset.SHA256, "BDC7E621668390B032997231A9793D44AEC95C7D147E3639659AA0C7D55381D5") {
		t.Fatalf("LiluReleaseAsset.SHA256 = %q", LiluReleaseAsset.SHA256)
	}

	if VirtualSMCReleaseAsset.Name != "VirtualSMC-1.3.9-RELEASE.zip" {
		t.Fatalf("VirtualSMCReleaseAsset.Name = %q", VirtualSMCReleaseAsset.Name)
	}
	if VirtualSMCReleaseAsset.URL != "https://github.com/acidanthera/VirtualSMC/releases/download/1.3.9/VirtualSMC-1.3.9-RELEASE.zip" {
		t.Fatalf("VirtualSMCReleaseAsset.URL = %q", VirtualSMCReleaseAsset.URL)
	}
	if !strings.EqualFold(VirtualSMCReleaseAsset.SHA256, "977951FB7437B7FF3ABF9F51A51A9CE305812282F78EE7F01FAA36556C33ED3C") {
		t.Fatalf("VirtualSMCReleaseAsset.SHA256 = %q", VirtualSMCReleaseAsset.SHA256)
	}

	if len(PinnedKextAssets) != 2 || len(PinnedNativeOpenCoreAssets) != 4 {
		t.Fatalf("unexpected slice lengths: kexts=%d native=%d", len(PinnedKextAssets), len(PinnedNativeOpenCoreAssets))
	}
	mirror := netproxy.GitHubMirrorConfig{Enabled: true, URL: netproxy.DefaultGitHubMirrorURL}
	for _, asset := range PinnedKextAssets {
		rewritten := netproxy.RewriteGitHubURLWith(mirror, asset.URL)
		if rewritten == asset.URL || !strings.HasPrefix(rewritten, netproxy.DefaultGitHubMirrorURL+"/") {
			t.Fatalf("asset %s did not rewrite through mirror: %s", asset.Name, rewritten)
		}
	}
}

func TestOpenCoreAssetCacheEnsureKextsRetainsLicenseAndReusesOffline(t *testing.T) {
	liluZip := makeZipBytes(t, map[string][]byte{
		"Lilu.kext/Contents/Info.plist":     []byte("<plist>lilu</plist>"),
		"Lilu.kext/Contents/MacOS/Lilu":     []byte("lilu-bin"),
		"LICENSE":                           []byte("BSD-3-Clause Acidanthera Lilu"),
		"__MACOSX/Lilu.kext/._Info.plist":   []byte("junk"),
		"Lilu.kext/.DS_Store":               []byte("junk"),
	})
	vsmcZip := makeZipBytes(t, map[string][]byte{
		"Kexts/VirtualSMC.kext/Contents/Info.plist":     []byte("<plist>vsmc</plist>"),
		"Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC": []byte("vsmc-bin"),
		"Docs/LICENSE.txt":                              []byte("BSD-3-Clause Acidanthera VirtualSMC"),
	})
	ocZip := makeZipBytes(t, map[string][]byte{"X64/EFI/BOOT/BOOTx64.efi": []byte("boot")})
	resZip := makeZipBytes(t, map[string][]byte{"OcBinaryData/Resources/Audio/OCEFIAudio_VoiceOver_Boot.mp3": []byte("chime")})

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/lilu.zip":
			_, _ = w.Write(liluZip)
		case "/vsmc.zip":
			_, _ = w.Write(vsmcZip)
		case "/oc.zip":
			_, _ = w.Write(ocZip)
		case "/res.zip":
			_, _ = w.Write(resZip)
		default:
			http.NotFound(w, r)
		}
	}))

	cache := &OpenCoreAssetCache{
		XDGCacheDir: t.TempDir(),
		Client:      srv.Client(),
		OpenCoreAsset: PinnedAsset{
			Name:   "OpenCore-test.zip",
			URL:    srv.URL + "/oc.zip",
			SHA256: sha256HexBytes(ocZip),
			Step:   "oc",
		},
		BinaryDataAsset: PinnedAsset{
			Name:   "OcBinaryData-test.zip",
			URL:    srv.URL + "/res.zip",
			SHA256: sha256HexBytes(resZip),
			Step:   "res",
		},
		LiluAsset: PinnedAsset{
			Name:   "Lilu-1.7.3-RELEASE.zip",
			URL:    srv.URL + "/lilu.zip",
			SHA256: sha256HexBytes(liluZip),
			Step:   "lilu",
		},
		VirtualSMCAsset: PinnedAsset{
			Name:   "VirtualSMC-1.3.9-RELEASE.zip",
			URL:    srv.URL + "/vsmc.zip",
			SHA256: sha256HexBytes(vsmcZip),
			Step:   "vsmc",
		},
	}

	got, err := cache.EnsureOpenCoreAssets(context.Background())
	if err != nil {
		t.Fatalf("EnsureOpenCoreAssets: %v", err)
	}
	if hits.Load() != 4 {
		t.Fatalf("expected 4 HTTP hits on cold cache, got %d", hits.Load())
	}

	// Verify extracted kext files and preserved upstream LICENSE files.
	if b, err := os.ReadFile(filepath.Join(got.Kexts.LiluKextDir, "Contents", "MacOS", "Lilu")); err != nil || string(b) != "lilu-bin" {
		t.Fatalf("Lilu binary mismatch: err=%v got=%q", err, string(b))
	}
	if b, err := os.ReadFile(filepath.Join(got.Kexts.VirtualSMCKextDir, "Contents", "MacOS", "VirtualSMC")); err != nil || string(b) != "vsmc-bin" {
		t.Fatalf("VirtualSMC binary mismatch: err=%v got=%q", err, string(b))
	}
	if b, err := os.ReadFile(got.Kexts.LiluLicensePath); err != nil || string(b) != "BSD-3-Clause Acidanthera Lilu" {
		t.Fatalf("Lilu LICENSE not retained: path=%q err=%v got=%q", got.Kexts.LiluLicensePath, err, string(b))
	}
	if b, err := os.ReadFile(got.Kexts.VirtualSMCLicensePath); err != nil || string(b) != "BSD-3-Clause Acidanthera VirtualSMC" {
		t.Fatalf("VirtualSMC LICENSE not retained: path=%q err=%v got=%q", got.Kexts.VirtualSMCLicensePath, err, string(b))
	}

	// Shut down server completely and verify 100% offline cache reuse.
	srv.Close()
	gotOffline, err := cache.EnsureOpenCoreAssets(context.Background())
	if err != nil {
		t.Fatalf("offline EnsureOpenCoreAssets failed: %v", err)
	}
	if gotOffline.Kexts != got.Kexts || hits.Load() != 4 {
		t.Fatalf("offline reuse mismatch: got=%+v want=%+v hits=%d", gotOffline.Kexts, got.Kexts, hits.Load())
	}
}

func TestOpenCoreAssetCacheRejectsZipSlip(t *testing.T) {
	badZip := makeZipBytes(t, map[string][]byte{
		"../evil.txt":                   []byte("pwned"),
		"Lilu.kext/Contents/Info.plist": []byte("<plist/>"),
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(badZip)
	}))
	defer srv.Close()

	cache := &OpenCoreAssetCache{
		XDGCacheDir: t.TempDir(),
		Client:      srv.Client(),
		LiluAsset: PinnedAsset{
			Name:   "Lilu-evil.zip",
			URL:    srv.URL,
			SHA256: sha256HexBytes(badZip),
			Step:   "lilu",
		},
		VirtualSMCAsset: PinnedAsset{
			Name:   "VirtualSMC-evil.zip",
			URL:    srv.URL,
			SHA256: sha256HexBytes(badZip),
			Step:   "vsmc",
		},
	}
	if _, err := cache.EnsureKexts(context.Background()); err == nil || !strings.Contains(err.Error(), "unsafe zip entry") {
		t.Fatalf("expected zip-slip rejection, got %v", err)
	}
}
