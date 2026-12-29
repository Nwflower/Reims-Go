package uishell

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Nwflower/reims-go/internal/coreipc"
)

func TestHeadErrorsHaveNoBody(t *testing.T) {
	for _, tc := range []struct {
		name     string
		upstream http.Handler
		status   int
	}{
		{"unavailable", &coreipc.AssetProxyHandler{}, 503},
		{"error body", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", 503)
		}), 503},
		{"oversize", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(make([]byte, maxAssetBytes+1))
		}), 502},
		{"aborted", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("ETag", "partial")
			_, _ = w.Write([]byte("partial"))
			panic(http.ErrAbortHandler)
		}), 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WailsAssets(tc.upstream).ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/", nil))
			if rec.Code != tc.status || rec.Body.Len() != 0 || rec.Header().Get("ETag") != "" {
				t.Fatalf("HEAD status %d, headers %v, body %d bytes", rec.Code, rec.Header(), rec.Body.Len())
			}
		})
	}
}

func TestAssetAdapterDoesNotSwallowOtherPanics(t *testing.T) {
	handler := WailsAssets(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("unrelated") }))
	defer func() {
		if recover() != "unrelated" {
			t.Fatal("unexpected panic handling")
		}
	}()
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

func TestAssetBufferEnforcesLimit(t *testing.T) {
	handler := WailsAssets(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", "truncated")
		w.WriteHeader(200)
		_, _ = w.Write(make([]byte, maxAssetBytes))
		_, _ = w.Write([]byte{1})
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 502 || rec.Header().Get("ETag") != "" || rec.Body.Len() > 100 {
		t.Fatal("committed an oversized response")
	}
}
