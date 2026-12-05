package installer

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/applevz"
)

func TestRestoreCacheDownloadValidatesBeforePublishing(t *testing.T) {
	const name = "UniversalMac_27.2.1_26B131_Restore.ipsw"
	const body = "local test fixture, not an Apple image"
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.Header().Set("x-amz-meta-digest-sha256", sum)
		w.Header().Set("ETag", `"mock"`)
		if r.Method != http.MethodHead {
			fmt.Fprint(w, body)
		}
	}))
	defer server.Close()
	meta, err := restoreHeader(t.Context(), server.Client(), server.URL)
	if err != nil || meta.digest != sum || meta.size != int64(len(body)) {
		t.Fatalf("HEAD metadata: %+v, %v", meta, err)
	}
	cache := RestoreCache{Dir: filepath.Join(t.TempDir(), "restore")}
	for _, valid := range []bool{false, true} {
		r := Release{Build: "26B131", Version: "27.2.1", URL: server.URL, Size: meta.size, Digest: meta.digest}
		if !valid {
			r.Digest = fmt.Sprintf("%064d", 0)
		}
		var inspected bool
		_, err := cache.download(t.Context(), r, name, server.Client(), func(_ context.Context, path string) (applevz.RestoreImage, error) {
			inspected = true
			if filepath.Ext(path) != ".ipsw" {
				t.Errorf("staged image must end in .ipsw: %s", path)
			}
			return applevz.RestoreImage{Version: r.Version, Build: r.Build}, nil
		}, nil)
		if (err == nil) != valid || inspected != valid {
			t.Fatalf("download valid=%t, inspected=%t: %v", valid, inspected, err)
		}
		list, err := cache.List()
		if err != nil || len(list) != map[bool]int{true: 1, false: 0}[valid] {
			t.Fatalf("cache valid=%t: %+v %v", valid, list, err)
		}
		if valid && (list[0].Kind != RestoreKind || list[0].Path != filepath.Join(cache.Dir, name) || list[0].Partial) {
			t.Fatalf("cached image: %+v", list[0])
		}
	}
	if err := cache.Delete(t.Context(), "../"+name); err == nil {
		t.Fatal("allowed deletion outside cache")
	}
	if err := cache.Delete(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	part := filepath.Join(cache.Dir, "UniversalMac_27.2.1_26B131_Restore.part.ipsw")
	if err := os.WriteFile(part, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := cache.List()
	if err != nil || len(list) != 1 || !list[0].Partial || list[0].Path != "" || list[0].Version != "27.2.1" {
		t.Fatalf("unsafe partial exposed: %+v %v", list, err)
	}
}

func TestRestoreCatalogRejectsUntrustedURLs(t *testing.T) {
	const name = "UniversalMac_27.2.1_26B131_Restore.ipsw"
	for _, tc := range []struct {
		base  string
		valid bool
	}{
		{"https://updates.cdn-apple.com/catalog/", true}, {"https://updates.apple.com/", true},
		{"http://updates.apple.com/", false}, {"https://updates.apple.com.evil.example/", false},
		{"https://other.example@updates.apple.com/", false}, {"https://updates.apple.com:9443/", false},
	} {
		r := Release{Version: "27.2.1", Build: "26B131", URL: tc.base + name}
		if _, err := restoreFilename(r); (err == nil) != tc.valid {
			t.Errorf("catalog source %s: %v", tc.base, err)
		}
		r.Build = "26B132"
		if _, err := restoreFilename(r); err == nil {
			t.Fatalf("catalog source accepted a mismatching build: %+v", r)
		}
	}
}
