package coreipc

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"testing"
	"time"
)

type nonBlockingRecorder struct {
	*httptest.ResponseRecorder
}

func (nonBlockingRecorder) NonBlockingAssetWrite() {}

func assetRequest(t *testing.T, p *AssetProxyHandler, path string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	p.ServeHTTP(nonBlockingRecorder{w}, httptest.NewRequestWithContext(t.Context(), "GET", path, nil))
	return w
}

func TestAssetConcurrencyAndCancellation(t *testing.T) {
	for _, side := range []string{"server", "proxy"} {
		t.Run(side, func(t *testing.T) {
			var s AssetProxyServer
			var p AssetProxyHandler
			limited := &s.limits
			if side == "proxy" {
				limited = &p.limits
			}
			limited.active = make(chan struct{}, 1)
			started, canceled := make(chan struct{}), make(chan struct{})
			ep, err := s.Start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/hold" {
					close(started)
					<-r.Context().Done()
					close(canceled)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := p.Update(ep); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := httptest.NewRequestWithContext(ctx, "GET", "/hold", nil)
			done := make(chan struct{})
			go func() {
				defer close(done)
				p.ServeHTTP(nonBlockingRecorder{httptest.NewRecorder()}, req)
			}()
			receive(t, started)
			if w := assetRequest(t, &p, "/"); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("saturated %s returned %d", side, w.Code)
			}
			cancel()
			receive(t, done)
			receive(t, canceled)
			deadline := time.Now().Add(time.Second)
			for len(s.limits.active) != 0 || len(p.limits.active) != 0 {
				if time.Now().After(deadline) {
					t.Fatal("canceled transfer held a slot")
				}
				runtime.Gosched()
			}
			if w := assetRequest(t, &p, "/"); w.Code != http.StatusNoContent {
				t.Fatalf("slot not reusable: %d", w.Code)
			}
		})
	}
}

// The other end of this pipe never reads. Only a real write deadline can
// unblock Write, even if the upstream context has already been canceled.
type blockedAssetWriter struct {
	*httptest.ResponseRecorder
	conn     net.Conn
	writeErr error
}

func (w *blockedAssetWriter) SetWriteDeadline(d time.Time) error {
	return w.conn.SetWriteDeadline(d)
}

func (w *blockedAssetWriter) Write(p []byte) (int, error) {
	n, err := w.conn.Write(p)
	w.writeErr = err
	return n, err
}

func serveAsset(p *AssetProxyHandler, w http.ResponseWriter, r *http.Request) (aborted any) {
	defer func() { aborted = recover() }()
	p.ServeHTTP(w, r)
	return nil
}

func TestAssetSlowConsumer(t *testing.T) {
	canceled := make(chan struct{})
	ep := startAssets(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/slow" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write(make([]byte, 8192))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(canceled)
	})
	var p AssetProxyHandler
	p.limits.active = make(chan struct{}, 1)
	p.limits.timeout = 150 * time.Millisecond
	if err := p.Update(ep); err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	w := &blockedAssetWriter{ResponseRecorder: httptest.NewRecorder(), conn: a}
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/slow", nil)
	done := make(chan any, 1)
	start := time.Now()
	go func() { done <- serveAsset(&p, w, req) }()
	if got := receive(t, done); got != http.ErrAbortHandler {
		t.Fatalf("expected aborted transfer, got %v", got)
	}
	elapsed := time.Since(start)
	var timeout net.Error
	if !errors.As(w.writeErr, &timeout) || !timeout.Timeout() || elapsed > time.Second {
		t.Fatalf("write returned %v after %s", w.writeErr, elapsed)
	}
	t.Logf("blocked write stopped after %s", elapsed)
	receive(t, canceled)
	if len(p.limits.active) != 0 || assetRequest(t, &p, "/").Code != http.StatusNoContent {
		t.Fatal("slow transfer retained its slot")
	}
}

type blockedNoDeadlineWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *blockedNoDeadlineWriter) Write(p []byte) (int, error) {
	w.writes++
	select {} // must never be called because begin() fails closed
}

func TestAssetRejectsUnknownWriterWithoutWriteDeadline(t *testing.T) {
	upstreamHits := 0
	ep := startAssets(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			upstreamHits++
		}
		w.WriteHeader(http.StatusNoContent)
	})
	var p AssetProxyHandler
	p.limits.active = make(chan struct{}, 1)
	p.limits.timeout = 150 * time.Millisecond
	if err := p.Update(ep); err != nil {
		t.Fatal(err)
	}
	w := &blockedNoDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/slow", nil)
	p.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	// Pre-capability-probe rejections (saturated slot, disallowed method, unset upstream)
	// must also never invoke Write on an unverified writer.
	p.limits.active <- struct{}{}
	wSat := &blockedNoDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	p.ServeHTTP(wSat, httptest.NewRequestWithContext(t.Context(), "GET", "/slow", nil))
	<-p.limits.active
	if wSat.Code != http.StatusServiceUnavailable || wSat.writes != 0 {
		t.Fatalf("saturated unknown writer: code=%d writes=%d", wSat.Code, wSat.writes)
	}
	wMethod := &blockedNoDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	p.ServeHTTP(wMethod, httptest.NewRequestWithContext(t.Context(), "POST", "/slow", nil))
	if wMethod.Code != http.StatusMethodNotAllowed || wMethod.Header().Get("Allow") != "GET, HEAD" || wMethod.writes != 0 {
		t.Fatalf("bad method unknown writer: code=%d allow=%q writes=%d", wMethod.Code, wMethod.Header().Get("Allow"), wMethod.writes)
	}
	var unconfigured AssetProxyHandler
	wUnset := &blockedNoDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	unconfigured.ServeHTTP(wUnset, httptest.NewRequestWithContext(t.Context(), "GET", "/slow", nil))
	if wUnset.Code != http.StatusServiceUnavailable || wUnset.writes != 0 {
		t.Fatalf("unset upstream unknown writer: code=%d writes=%d", wUnset.Code, wUnset.writes)
	}
	if w.writes != 0 || upstreamHits != 0 {
		t.Fatalf("unexpected writes=%d upstreamHits=%d (must fail closed before transfer)", w.writes, upstreamHits)
	}
	if len(p.limits.active) != 0 || assetRequest(t, &p, "/").Code != http.StatusNoContent {
		t.Fatal("rejected no-deadline transfer retained its slot")
	}
}

type panicDeadlineWriter struct {
	*httptest.ResponseRecorder
}

func (*panicDeadlineWriter) SetWriteDeadline(time.Time) error {
	panic("boom in SetWriteDeadline")
}

func TestAssetSetWriteDeadlinePanicReleasesSlot(t *testing.T) {
	ep := startAssets(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	var p AssetProxyHandler
	p.limits.active = make(chan struct{}, 1)
	if err := p.Update(ep); err != nil {
		t.Fatal(err)
	}
	w := &panicDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/", nil)
	if got := serveAsset(&p, w, req); got != "boom in SetWriteDeadline" {
		t.Fatalf("expected panic propagation, got %v", got)
	}
	if len(p.limits.active) != 0 || assetRequest(t, &p, "/").Code != http.StatusNoContent {
		t.Fatal("SetWriteDeadline panic leaked active slot")
	}
}

func TestAssetTransferDeadline(t *testing.T) {
	for _, side := range []string{"server", "proxy"} {
		t.Run(side, func(t *testing.T) {
			var s AssetProxyServer
			var p AssetProxyHandler
			want := context.DeadlineExceeded
			if side == "server" {
				s.limits.timeout = 150 * time.Millisecond
			} else {
				p.limits.timeout = 150 * time.Millisecond
				want = context.Canceled
			}
			ended := make(chan error, 1)
			ep, err := s.Start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-r.Context().Done()
				ended <- r.Context().Err()
			}))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := p.Update(ep); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			w := assetRequest(t, &p, "/")
			if err := receive(t, ended); !errors.Is(err, want) || time.Since(start) > time.Second {
				t.Fatal(err, time.Since(start))
			}
			if side == "proxy" && w.Code != http.StatusBadGateway {
				t.Fatal(w.Code)
			}
		})
	}
}

func TestAssetBodyLimit(t *testing.T) {
	const limit = 8192
	for _, side := range []string{"server", "proxy"} {
		t.Run(side, func(t *testing.T) {
			var s AssetProxyServer
			var p AssetProxyHandler
			if side == "server" {
				s.limits.bodyBytes = limit
			} else {
				p.limits.bodyBytes = limit
			}
			payload := bytes.Repeat([]byte("x"), limit)
			stopped := make(chan struct{})
			ep, err := s.Start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/declared":
					w.Header().Set("Content-Length", strconv.Itoa(limit+1))
					w.Header().Set("ETag", "oversized")
					w.WriteHeader(http.StatusOK)
					return
				case "/stream":
					defer close(stopped)
					w.(http.Flusher).Flush()
					_, _ = w.Write(payload)
					w.(http.Flusher).Flush()
					_, _ = w.Write([]byte("!"))
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				default:
					w.(http.Flusher).Flush()
					_, _ = w.Write(payload)
				}
			}))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := p.Update(ep); err != nil {
				t.Fatal(err)
			}
			w := assetRequest(t, &p, "/declared")
			if w.Code != http.StatusBadGateway || w.Header().Get("ETag") != "" {
				t.Fatal("oversized headers forwarded", w.Code)
			}
			w = httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), "GET", "/stream", nil)
			if got := serveAsset(&p, nonBlockingRecorder{w}, req); got != http.ErrAbortHandler || w.Body.Len() > limit {
				t.Fatalf("stream not cut off: %v, %d bytes", got, w.Body.Len())
			}
			receive(t, stopped)
			w = assetRequest(t, &p, "/exact")
			if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), payload) {
				t.Fatal("exact limit rejected", w.Code, w.Body.Len())
			}
		})
	}
}
