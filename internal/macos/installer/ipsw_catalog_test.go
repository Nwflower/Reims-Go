//go:build !darwin

package installer

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func buildTestIPSW(t *testing.T, version, build string, vma2 bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("BuildManifest.plist")
	if err != nil {
		t.Fatal(err)
	}
	product := "<string>Mac15,3</string>"
	if vma2 {
		product = "<string>VirtualMac2,1</string>"
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>ProductVersion</key><string>%s</string>
  <key>ProductBuildVersion</key><string>%s</string>
  <key>SupportedProductTypes</key><array>%s</array>
</dict></plist>`, version, build, product)
	if _, err := w.Write([]byte(plist)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseAppleIPSWCatalogBorrowsPhysicalMacSHA1(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
  <key>MobileDeviceSoftwareVersionsByVersion</key>
  <dict>
    <key>1</key>
    <dict>
      <key>MobileDeviceSoftwareVersions</key>
      <dict>
        <key>Mac15,3</key>
        <dict>
          <key>26B131</key>
          <dict><key>Restore</key><dict>
            <key>ProductVersion</key><string>27.2.1</string>
            <key>BuildVersion</key><string>26B131</string>
            <key>FirmwareURL</key><string>http://updates.cdn-apple.com/x/UniversalMac_27.2.1_26B131_Restore.ipsw</string>
            <key>FirmwareSHA1</key><string>834E8FD6D68520B2CABF0DC66CEA28C2FC1462DF</string>
          </dict></dict>
        </dict>
        <key>VirtualMac2,1</key>
        <dict>
          <key>26B131</key>
          <dict><key>Restore</key><dict>
            <key>ProductVersion</key><string>27.2.1</string>
            <key>BuildVersion</key><string>26B131</string>
            <key>FirmwareURL</key><string>http://updates.cdn-apple.com/x/UniversalMac_27.2.1_26B131_Restore.ipsw</string>
          </dict></dict>
        </dict>
      </dict>
    </dict>
  </dict>
</dict></plist>`
	got, err := ParseAppleIPSWCatalog([]byte(xml))
	if err != nil {
		t.Fatalf("ParseAppleIPSWCatalog: %v", err)
	}
	if len(got) != 1 || got[0].Version != "27.2.1" || got[0].Build != "26B131" {
		t.Fatalf("unexpected entries: %+v", got)
	}
	if got[0].Digest != "834e8fd6d68520b2cabf0dc66cea28c2fc1462df" {
		t.Fatalf("Digest = %q, want borrowed SHA-1", got[0].Digest)
	}
	if !strings.HasPrefix(got[0].URL, "https://updates.cdn-apple.com/") {
		t.Fatalf("URL = %q, want upgraded https", got[0].URL)
	}
}

func TestRestoreCacheDownloadResumeVerifyAndDelete(t *testing.T) {
	payload := buildTestIPSW(t, "27.2.1", "26B131", true)
	sum := sha1.Sum(payload)
	sha1Hex := hex.EncodeToString(sum[:])
	const name = "UniversalMac_27.2.1_26B131_Restore.ipsw"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"etag-v1"`)
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			startStr := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.Atoi(startStr)
			if start > 0 && start < len(payload) && r.Header.Get("If-Range") == `"etag-v1"` {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)-start))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start:])
				return
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cache := RestoreCache{Dir: t.TempDir()}
	part := filepath.Join(cache.Dir, "UniversalMac_27.2.1_26B131_Restore.part.ipsw")
	if err := os.WriteFile(part, payload[:32], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part+".etag", []byte(`"etag-v1"`), 0o600); err != nil {
		t.Fatal(err)
	}

	rel := Release{
		Version: "27.2.1",
		Build:   "26B131",
		Size:    int64(len(payload)),
		Digest:  sha1Hex,
		URL:     srv.URL + "/" + name,
	}
	res, err := cache.download(t.Context(), rel, name, srv.Client(), nil)
	if err != nil {
		t.Fatalf("download resume: %v", err)
	}
	if res.Version != "27.2.1" || res.Build != "26B131" || filepath.Base(res.Image) != name {
		t.Fatalf("unexpected Result: %+v", res)
	}

	list, err := cache.List()
	if err != nil || len(list) != 1 || list[0].Partial || list[0].Build != "26B131" {
		t.Fatalf("List = (%+v, %v)", list, err)
	}
	if err := cache.Delete(t.Context(), name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	after, err := cache.List()
	if err != nil || len(after) != 0 {
		t.Fatalf("List after delete = (%+v, %v)", after, err)
	}
}

func TestRestoreCacheDownloadRestartsOnBad206RangeOrETagMismatch(t *testing.T) {
	payload := buildTestIPSW(t, "27.2.1", "26B131", true)
	sum := sha1.Sum(payload)
	sha1Hex := hex.EncodeToString(sum[:])
	const name = "UniversalMac_27.2.1_26B131_Restore.ipsw"

	for _, tc := range []struct {
		name     string
		etag     string
		badRange bool
	}{
		{"mismatched ETag on 206", `"etag-v2"`, false},
		{"mismatched Content-Range start on 206", `"etag-v1"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.Header().Set("ETag", tc.etag)
				if r.Header.Get("Range") != "" {
					if tc.badRange {
						w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
					} else {
						w.Header().Set("Content-Range", fmt.Sprintf("bytes 32-%d/%d", len(payload)-1, len(payload)))
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)-32))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(payload[32:])
					return
				}
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				_, _ = w.Write(payload)
			}))
			defer srv.Close()

			cache := RestoreCache{Dir: t.TempDir()}
			part := filepath.Join(cache.Dir, "UniversalMac_27.2.1_26B131_Restore.part.ipsw")
			// Write corrupted prefix from an obsolete version so blindly appending
			// the 206 response would corrupt the final archive.
			if err := os.WriteFile(part, bytes.Repeat([]byte("X"), 32), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(part+".etag", []byte(`"etag-v1"`), 0o600); err != nil {
				t.Fatal(err)
			}
			rel := Release{
				Version: "27.2.1",
				Build:   "26B131",
				Size:    int64(len(payload)),
				Digest:  sha1Hex,
				URL:     srv.URL + "/" + name,
			}
			res, err := cache.download(t.Context(), rel, name, srv.Client(), nil)
			if err != nil {
				t.Fatalf("expected clean fallback full download, got err: %v", err)
			}
			if requests < 2 {
				t.Fatalf("expected fallback retry after bad 206, requests=%d", requests)
			}
			got, err := os.ReadFile(res.Image)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("downloaded IPSW corrupted after bad 206 (err=%v)", err)
			}
		})
	}
}

func TestRestoreCacheDownloadRequiresDigestAndSupportsHEADSHA256(t *testing.T) {
	payload := buildTestIPSW(t, "27.2.1", "26B131", true)
	sha256Sum := sha256.Sum256(payload)
	sha256Hex := hex.EncodeToString(sha256Sum[:])
	const name = "UniversalMac_27.2.1_26B131_Restore.ipsw"

	// 1. Missing digest in both Release and HEAD must fail closed without downloading body.
	getCalls := 0
	noDigestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			getCalls++
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer noDigestSrv.Close()
	cache := RestoreCache{Dir: t.TempDir()}
	rel := Release{Version: "27.2.1", Build: "26B131", Size: int64(len(payload)), URL: noDigestSrv.URL + "/" + name}
	if _, err := cache.download(t.Context(), rel, name, noDigestSrv.Client(), nil); err == nil {
		t.Fatal("expected fail-closed rejection when IPSW has no SHA-1 or SHA-256 digest")
	}
	if getCalls != 0 {
		t.Fatalf("downloaded IPSW body despite missing digest (getCalls=%d)", getCalls)
	}

	// 2. Missing catalog SHA-1 falls back to verified x-amz-meta-digest-sha256 from HEAD.
	headDigestSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"etag-sha256"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.Header().Set("x-amz-meta-digest-sha256", sha256Hex)
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer headDigestSrv.Close()
	rel2 := Release{Version: "27.2.1", Build: "26B131", URL: headDigestSrv.URL + "/" + name}
	res, err := cache.download(t.Context(), rel2, name, headDigestSrv.Client(), nil)
	if err != nil || filepath.Base(res.Image) != name {
		t.Fatalf("expected HEAD SHA-256 verification to succeed: (%+v, %v)", res, err)
	}
}
