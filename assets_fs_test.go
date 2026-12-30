package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/wailsapp/wails/v2/pkg/assetserver"
	assetopts "github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type countingAssets struct {
	fs.FS
	opens atomic.Int32
}

func (f *countingAssets) Open(name string) (fs.File, error) {
	if name == "frontend/dist/app.js.gz" {
		f.opens.Add(1)
	}
	return f.FS.Open(name)
}

func TestCompressedAssetsShareInflationAcrossConcurrentReaders(t *testing.T) {
	const name = "frontend/dist/app.js"
	raw := bytes.Repeat([]byte("console.log(42);"), 8192)
	base := &countingAssets{FS: fstest.MapFS{name + ".gz": {Data: gzipBytes(t, raw)}}}
	assets := newCompressedAssetsFS(base)
	entries, err := fs.ReadDir(assets, "frontend/dist")
	if err != nil || len(entries) != 1 || base.opens.Load() != 0 {
		t.Fatalf("expected lazy directory listing, got %v, %v", entries, err)
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			if i%2 == 0 {
				info, err := entries[0].Info()
				if err != nil || info.Size() != int64(len(raw)) {
					t.Errorf("Info: %v, %v", info, err)
				}
			}
			got, err := fs.ReadFile(assets, name)
			if err != nil || !bytes.Equal(got, raw) {
				t.Errorf("read %d bytes: %v", len(got), err)
			}
		})
	}
	wg.Wait()
	if info, err := fs.Stat(assets, name); err != nil || info.Size() != int64(len(raw)) || base.opens.Load() != 1 {
		t.Fatalf("Stat: %v, %v, gzip opens = %d", info, err, base.opens.Load())
	}
}

func TestCompressedAssetsFSServesWailsAssetHandler(t *testing.T) {
	indexHTML := []byte("<!doctype html><html><body>reims-go</body></html>")
	appJS := []byte("console.log('reims-go');")
	fontBytes := []byte("wOF2-binary-font")

	rawFS := fstest.MapFS{
		"frontend/dist/index.html.gz":      {Data: gzipBytes(t, indexHTML)},
		"frontend/dist/assets/index.js.gz": {Data: gzipBytes(t, appJS)},
		"frontend/dist/assets/inter.woff2": {Data: fontBytes},
	}

	vfs := newCompressedAssetsFS(rawFS)

	// Direct Open & Seek on gzipped file
	f, err := vfs.Open("frontend/dist/assets/index.js")
	if err != nil {
		t.Fatalf("Open gzipped asset: %v", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Name() != "index.js" || info.Size() != int64(len(appJS)) {
		t.Fatalf("Stat = (%v, %v), want name=index.js size=%d", info, err, len(appJS))
	}
	got, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(got, appJS) {
		t.Fatalf("ReadAll = %q, %v", got, err)
	}
	if seeker, ok := f.(io.Seeker); !ok {
		t.Fatal("decompressed asset file must implement io.Seeker")
	} else if pos, err := seeker.Seek(0, io.SeekStart); err != nil || pos != 0 {
		t.Fatalf("Seek(0) = %d, %v", pos, err)
	}

	// ReadDir strips .gz suffixes
	entries, err := fs.ReadDir(vfs, "frontend/dist/assets")
	if err != nil || len(entries) != 2 {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}
	if entries[0].Name() != "index.js" || entries[1].Name() != "inter.woff2" {
		t.Fatalf("entry names = %q, %q", entries[0].Name(), entries[1].Name())
	}

	// End-to-end through Wails NewAssetHandler
	h, err := assetserver.NewAssetHandler(assetopts.Options{Assets: vfs}, nil)
	if err != nil {
		t.Fatalf("NewAssetHandler: %v", err)
	}
	for _, tc := range []struct {
		url  string
		want []byte
	}{
		{"/", indexHTML},
		{"/assets/index.js", appJS},
		{"/assets/inter.woff2", fontBytes},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), tc.want) {
			t.Errorf("GET %s = %d %q, want 200 %q", tc.url, rec.Code, rec.Body.Bytes(), tc.want)
		}
	}
}
