package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/downloader"
)

func buildCNKLBytes(data []byte, chunkSize int) []byte {
	var entries [][]byte
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		sum := sha256.Sum256(data[off:end])
		entry := make([]byte, 36)
		binary.LittleEndian.PutUint32(entry[0:4], uint32(end-off))
		copy(entry[4:36], sum[:])
		entries = append(entries, entry)
	}
	hdr := make([]byte, 36)
	copy(hdr[0:4], "CNKL")
	binary.LittleEndian.PutUint32(hdr[4:8], 36)
	hdr[8] = 1
	hdr[9] = 1
	hdr[10] = 2
	binary.LittleEndian.PutUint64(hdr[12:20], uint64(len(entries)))
	binary.LittleEndian.PutUint64(hdr[20:28], 36)
	binary.LittleEndian.PutUint64(hdr[28:36], uint64(36+len(entries)*36))
	out := append([]byte{}, hdr...)
	for _, e := range entries {
		out = append(out, e...)
	}
	return out
}

func TestResolveOnlineReleaseAndFilename(t *testing.T) {
	cases := []struct {
		query    string
		wantSlug string
		wantFile string
	}{
		{"latest", "tahoe", "macOS-Tahoe-online-installer.dmg"},
		{"tahoe", "tahoe", "macOS-Tahoe-online-installer.dmg"},
		{"26", "tahoe", "macOS-Tahoe-online-installer.dmg"},
		{"13.7.8", "ventura", "macOS-Ventura-online-installer.dmg"},
		{"macOS Big Sur", "big-sur", "macOS-Big-Sur-online-installer.dmg"},
	}
	for _, tc := range cases {
		r, ok := resolveOnlineRelease(builtinOnlineReleases, tc.query)
		if !ok || r.Slug != tc.wantSlug {
			t.Fatalf("resolveOnlineRelease(%q) = (%v, %v), want %q", tc.query, r.Slug, ok, tc.wantSlug)
		}
		if got := onlineImageFilename(r); got != tc.wantFile {
			t.Fatalf("onlineImageFilename(%q) = %q, want %q", tc.query, got, tc.wantFile)
		}
	}
}

func TestOSRecoveryHandshakeAndTokenRefreshParallelDownload(t *testing.T) {
	payload := bytes.Repeat([]byte("apple-recovery-base-system-"), 3000) // ~81 KB
	clBytes := buildCNKLBytes(payload, 16*1024)

	var (
		tokenSeq atomic.Int32
		srvURL   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "test-session"})
			w.WriteHeader(http.StatusOK)
		case "/InstallationPayload/RecoveryImage":
			if !strings.Contains(r.Header.Get("Cookie"), "session=test-session") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			seq := tokenSeq.Add(1)
			tok := fmt.Sprintf("tok-%d", seq)
			fmt.Fprintf(w, "AU: %s/BaseSystem.dmg\nAT: %s\nCU: %s/BaseSystem.chunklist\nCT: %s\n",
				srvURL, tok, srvURL, tok)
		case "/BaseSystem.chunklist":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(clBytes)
		case "/BaseSystem.dmg":
			// Reject the first token to verify RefreshHeaders works mid-download.
			if r.Header.Get("Cookie") == "AssetToken=tok-1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Cookie") != "AssetToken=tok-2" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rng, "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			chunk := payload[start : end+1]
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(chunk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	ctx := context.Background()
	asset, err := fetchRecoveryAsset(ctx, srv.Client(), srv.URL, "Mac-B4831CEBD52A0C4C", "latest")
	if err != nil {
		t.Fatalf("fetchRecoveryAsset: %v", err)
	}
	gotCL, err := fetchRecoveryChunklist(ctx, srv.Client(), asset)
	if err != nil || !bytes.Equal(gotCL, clBytes) {
		t.Fatalf("fetchRecoveryChunklist failed: err=%v", err)
	}

	dest := filepath.Join(t.TempDir(), "BaseSystem.dmg")
	dl := downloader.NewParallelDownloader(func() downloader.ParallelOptions {
		return downloader.ParallelOptions{
			Connections:  4,
			ProxyMode:    downloader.ProxyModeDirect,
			StallTimeout: 5 * time.Second,
			MaxRetries:   4,
		}
	})
	err = dl.Download(ctx, downloader.Request{
		URL:            asset.AssetURL,
		DestPath:       dest,
		ExpectedSize:   int64(len(payload)),
		IntegrityBytes: gotCL,
		Headers:        recoveryHeaders(asset.AssetToken),
		Resume:         true,
		DirectHint:     true,
		RefreshHeaders: func(rctx context.Context) (map[string]string, error) {
			fresh, ferr := fetchRecoveryAsset(rctx, srv.Client(), srv.URL, "Mac-B4831CEBD52A0C4C", "latest")
			if ferr != nil {
				return nil, ferr
			}
			return recoveryHeaders(fresh.AssetToken), nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("parallel recovery download with token refresh failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded recovery payload mismatch (err=%v)", err)
	}
	if tokenSeq.Load() < 2 {
		t.Fatalf("expected token refresh to run, tokenSeq=%d", tokenSeq.Load())
	}
}

func TestFetchMatchingRecoveryAssetMatchesPartitionChunklist(t *testing.T) {
	if got := recoveryOSTypeForBoard("tahoe"); got != "latest" {
		t.Fatalf("tahoe osType = %q, want latest", got)
	}
	for _, slug := range []string{"sequoia", "sonoma", "ventura", "monterey", "big-sur", "catalina", "mojave", "high-sierra"} {
		if got := recoveryOSTypeForBoard(slug); got != "default" {
			t.Fatalf("%s osType = %q, want default", slug, got)
		}
	}

	wantCL := buildCNKLBytes([]byte("ventura-default-basesystem-payload"), 16)
	wrongCL := buildCNKLBytes([]byte("different-latest-basesystem-payload"), 16)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "s1"})
			w.WriteHeader(http.StatusOK)
		case "/InstallationPayload/RecoveryImage":
			buf := new(bytes.Buffer)
			_, _ = buf.ReadFrom(r.Body)
			if strings.Contains(buf.String(), "os=default") {
				fmt.Fprintf(w, "AU: %s/default.dmg\nAT: td\nCU: %s/default.chunklist\nCT: td\n", srvURL, srvURL)
			} else {
				fmt.Fprintf(w, "AU: %s/latest.dmg\nAT: tl\nCU: %s/latest.chunklist\nCT: tl\n", srvURL, srvURL)
			}
		case "/default.chunklist":
			_, _ = w.Write(wantCL)
		case "/latest.chunklist":
			_, _ = w.Write(wrongCL)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	// Even if queried for tahoe (primary=latest), it must detect the mismatch
	// against wantCL and fall back to os=default whose chunklist matches.
	asset, osType, err := fetchMatchingRecoveryAsset(context.Background(), srv.Client(), srv.URL, "Mac-B4831CEBD52A0C4C", "tahoe", wantCL)
	if err != nil {
		t.Fatalf("fetchMatchingRecoveryAsset: %v", err)
	}
	if osType != "default" || !strings.HasSuffix(asset.AssetURL, "/default.dmg") {
		t.Fatalf("got osType=%q url=%q, want default /default.dmg", osType, asset.AssetURL)
	}
}
