package uishell

import (
	"net/http"

	"github.com/Nwflower/reims-go/internal/coreipc"
)

const maxAssetBytes = 16 << 20

// Only this private memory buffer is nonblocking. In particular, never
// confer that capability on the writer passed by Wails or its middleware.
type assetBuffer struct {
	header http.Header
	status int
	body   []byte
}

var _ coreipc.NonBlockingResponseWriter = (*assetBuffer)(nil)

func (*assetBuffer) NonBlockingAssetWrite() {}
func (b *assetBuffer) Header() http.Header  { return b.header }
func (b *assetBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *assetBuffer) Write(data []byte) (int, error) {
	if len(data) > maxAssetBytes-len(b.body) {
		panic(http.ErrAbortHandler)
	}
	if len(data) > cap(b.body)-len(b.body) {
		next := make([]byte, len(b.body), min(maxAssetBytes, max(2*cap(b.body), len(b.body)+len(data))))
		copy(next, b.body)
		b.body = next
	}
	b.WriteHeader(http.StatusOK)
	b.body = append(b.body, data...)
	return len(data), nil
}

// AbortHandler signals a mid-stream read failure, including Core teardown.
// net/http normally handles this panic at the socket boundary. Wails does not.
func (b *assetBuffer) receive(upstream http.Handler, r *http.Request) (complete bool) {
	defer func() {
		if p := recover(); p != nil && p != http.ErrAbortHandler {
			panic(p)
		}
	}()
	upstream.ServeHTTP(b, r)
	return true
}

// WailsAssets commits only complete responses to the Wails AssetServer.
// The outer writer may be a contentTypeSniffer with no optional methods.
func WailsAssets(upstream http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := assetBuffer{header: make(http.Header)}
		if !b.receive(upstream, r) {
			// Discard the partial response and commit errors through the same
			// HEAD-aware path as completed upstream responses.
			b = assetBuffer{header: make(http.Header)}
			http.Error(&b, "assets unavailable", http.StatusBadGateway)
		}
		for name, values := range b.header {
			w.Header()[name] = values
		}
		if b.status != 0 {
			w.WriteHeader(b.status)
		}
		if r.Method != http.MethodHead && len(b.body) > 0 {
			_, _ = w.Write(b.body)
		}
	})
}
