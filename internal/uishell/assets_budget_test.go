package uishell

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/plugin/uiassets"
)

// Like the Wails middleware this writer exposes no optional interfaces.
type stalledWriter struct {
	http.ResponseWriter
	entered chan<- int
	release <-chan struct{}
}

func (w stalledWriter) Write(p []byte) (int, error) {
	w.entered <- len(p)
	<-w.release
	return len(p), nil
}

func TestAssetBudgetThroughOuterWrite(t *testing.T) {
	const count = maxBufferedAssetBytes / maxAssetBytes
	chunk := make([]byte, 32<<10)
	upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "private")
		w.Header().Set("Content-Length", strconv.Itoa(maxAssetBytes))
		w.WriteHeader(200)
		if r.Method != "HEAD" {
			for range maxAssetBytes / len(chunk) {
				_, _ = w.Write(chunk)
			}
		}
	})
	entered := make(chan int, count)
	release := make(chan struct{})
	var group sync.WaitGroup
	resume := sync.OnceFunc(func() { close(release); group.Wait() })
	defer resume()
	for range count {
		group.Go(func() {
			w := stalledWriter{httptest.NewRecorder(), entered, release}
			WailsAssets(upstream).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		})
	}
	for range count {
		select {
		case n := <-entered:
			if n != maxAssetBytes {
				t.Fatalf("blocked body size %d", n)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("response failed to reach Wails")
		}
	}
	if n := bufferedAssetBytes.Load(); n != maxBufferedAssetBytes {
		t.Fatalf("held %d bytes", n)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		WailsAssets(upstream).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		done <- rec
	}()
	select {
	case rec := <-done:
		if rec.Code != 503 || rec.Header().Get("ETag") != "" || rec.Body.Len() > 100 {
			t.Fatalf("overload leaked response: %d", rec.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waited for a blocked writer instead of returning 503")
	}
	head := httptest.NewRecorder()
	WailsAssets(upstream).ServeHTTP(head, httptest.NewRequest("HEAD", "/", nil))
	if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(maxAssetBytes) {
		t.Fatal("HEAD used body budget")
	}
	resume()
	if n := bufferedAssetBytes.Load(); n != 0 {
		t.Fatalf("leaked %d bytes", n)
	}
	rec := httptest.NewRecorder()
	WailsAssets(upstream).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || rec.Body.Len() != maxAssetBytes || bufferedAssetBytes.Load() != 0 {
		t.Fatal("budget not reusable")
	}
}

func TestAssetStreamingBudgetAndAbort(t *testing.T) {
	// Simulate other responses leaving only enough space for the first chunk.
	const held = maxBufferedAssetBytes - 32
	bufferedAssetBytes.Add(held)
	defer bufferedAssetBytes.Add(-held)
	handler := WailsAssets(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "partial")
		_, _ = w.Write(make([]byte, 32))
		if bufferedAssetBytes.Load() != maxBufferedAssetBytes {
			t.Fatal("first chunk uncharged")
		}
		_, _ = w.Write([]byte("overflow"))
		t.Fatal("streaming continued after overload")
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 503 || rec.Header().Get("ETag") != "" || bufferedAssetBytes.Load() != held {
		t.Fatal("streaming overflow not rolled back")
	}
}

func TestAssetDeclaredLength(t *testing.T) {
	const size = 100003
	for _, n := range []int{size - 1, size, size + 1} {
		h := WailsAssets(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(size))
			w.WriteHeader(200)
			b := w.(*assetBuffer)
			if cap(b.body) != size || bufferedAssetBytes.Load() != size {
				t.Fatal("not precisely preallocated")
			}
			_, _ = w.Write([]byte("x"))
			_, _ = w.Write(make([]byte, n-1))
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		if n == size {
			if rec.Code != 200 || rec.Body.Len() != size {
				t.Fatal("valid response rejected")
			}
		} else if rec.Code != 502 || rec.Header().Get("Content-Length") != "" || rec.Body.Len() > 100 {
			t.Fatalf("committed wrong size %d", n)
		}
		if bufferedAssetBytes.Load() != 0 {
			t.Fatal("leaked reservation")
		}
	}
}

func TestAssetRejectsInvalidLengths(t *testing.T) {
	for _, values := range [][]string{{""}, {"-1"}, {"+1"}, {"1x"}, {"18446744073709551616"}, {"1", "1"}, {"1, 1"}, {"0"}} {
		for _, method := range []string{"GET", "HEAD"} {
			rec := httptest.NewRecorder()
			WailsAssets(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Length"] = values
				_, _ = w.Write([]byte("x"))
			})).ServeHTTP(rec, httptest.NewRequest(method, "/", nil))
			if rec.Code != 502 || method == "HEAD" && rec.Body.Len() != 0 || bufferedAssetBytes.Load() != 0 {
				t.Fatalf("%s length %q: status=%d body=%d", method, values, rec.Code, rec.Body.Len())
			}
		}
	}
}

func TestHeadCumulativeLimit(t *testing.T) {
	rec := httptest.NewRecorder()
	WailsAssets(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1<<20)
		for range maxAssetBytes / len(chunk) {
			_, _ = w.Write(chunk)
			if bufferedAssetBytes.Load() != 0 || cap(w.(*assetBuffer).body) != 0 {
				t.Fatal("HEAD allocated body")
			}
		}
		_, _ = w.Write([]byte("x"))
		t.Fatal("HEAD exceeded limit")
	})).ServeHTTP(rec, httptest.NewRequest("HEAD", "/", nil))
	if rec.Code != 502 || rec.Body.Len() != 0 {
		t.Fatalf("status=%d body=%d", rec.Code, rec.Body.Len())
	}
}

func TestPluginAssetsExactLengthThroughProxy(t *testing.T) {
	dir := t.TempDir()
	assets := uiassets.NewAssetServer(func(id string) (string, bool) { return dir, id == "test.asset" })
	var server coreipc.AssetProxyServer
	ep, err := server.Start(assets)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var proxy coreipc.AssetProxyHandler
	if err := proxy.Update(ep); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"font.woff2": bytes.Repeat([]byte("abc"), 100003),
		"icon.svg":   []byte("<svg><script>remove()</script><path/></svg>"),
		"style.css":  []byte("body { color: red; }"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		want := raw
		if name == "icon.svg" {
			want = uiassets.SanitizeSVG(raw)
		}
		for _, method := range []string{"GET", "HEAD"} {
			rec := httptest.NewRecorder()
			expected := want
			if method == "HEAD" {
				expected = nil
			}
			WailsAssets(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxy.ServeHTTP(w, r)
				b := w.(*assetBuffer)
				if !b.hasLength || b.declared != len(want) || cap(b.body) != len(expected) {
					t.Fatalf("%s %s length=%d cap=%d", method, name, b.declared, cap(b.body))
				}
			})).ServeHTTP(rec, httptest.NewRequest(method, assets.AssetURL("test.asset", name), nil))
			if rec.Code != 200 || rec.Header().Get("Content-Length") != strconv.Itoa(len(want)) || !bytes.Equal(rec.Body.Bytes(), expected) {
				t.Fatalf("%s %s status=%d headers=%v", method, name, rec.Code, rec.Header())
			}
		}
	}
}

func BenchmarkAssetBuffer(b *testing.B) {
	const size = 4 << 20
	chunk := make([]byte, 32<<10)
	for _, kind := range []string{"length", "stream"} {
		b.Run(kind, func(b *testing.B) {
			header := make(http.Header)
			if kind == "length" {
				header.Set("Content-Length", strconv.Itoa(size))
			}
			b.ReportAllocs()
			b.SetBytes(size)
			for b.Loop() {
				buf := assetBuffer{header: header}
				for range size / len(chunk) {
					_, _ = buf.Write(chunk)
				}
				buf.release()
			}
			if bufferedAssetBytes.Load() != 0 {
				b.Fatal("leaked reservation")
			}
		})
	}
}
