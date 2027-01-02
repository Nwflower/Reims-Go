package uishell

import (
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/Nwflower/reims-go/internal/coreipc"
)

const (
	maxAssetBytes         = coreipc.MaxAssetBodyBytes
	maxBufferedAssetBytes = 64 << 20
)

// Shared across all Wails handlers and endpoint rotations. Count allocated
// capacity, including both arrays during a streaming buffer resize.
var bufferedAssetBytes atomic.Int64

// Only this private memory buffer is nonblocking. In particular, never
// confer that capability on the writer passed by Wails or its middleware.
type assetBuffer struct {
	header    http.Header
	status    int
	body      []byte
	head      bool
	declared  int
	hasLength bool
	written   int // Includes discarded HEAD chunks.
	rejected  int
}

var _ coreipc.NonBlockingResponseWriter = (*assetBuffer)(nil)

func (*assetBuffer) NonBlockingAssetWrite() {}
func (b *assetBuffer) Header() http.Header  { return b.header }
func (b *assetBuffer) WriteHeader(status int) {
	if b.status != 0 {
		return
	}
	b.status = status
	values := b.header.Values("Content-Length")
	if len(values) == 0 {
		return
	}
	if len(values) != 1 || len(b.header.Values("Transfer-Encoding")) != 0 {
		b.abort(http.StatusBadGateway)
	}
	size, err := strconv.ParseUint(values[0], 10, 64)
	if err != nil || size > maxAssetBytes {
		b.abort(http.StatusBadGateway)
	}
	b.hasLength = true
	b.declared = int(size)
	if status < 200 || status == http.StatusNoContent || status == http.StatusNotModified {
		b.declared = 0
	}
	if !b.head && b.declared > 0 {
		b.grow(b.declared)
	}
}

func (b *assetBuffer) abort(status int) {
	b.rejected = status
	panic(http.ErrAbortHandler)
}

func (b *assetBuffer) grow(size int) {
	for {
		used := bufferedAssetBytes.Load()
		if int64(size) > maxBufferedAssetBytes-used {
			b.abort(http.StatusServiceUnavailable)
		}
		if bufferedAssetBytes.CompareAndSwap(used, used+int64(size)) {
			break
		}
	}
	next := make([]byte, len(b.body), size)
	copy(next, b.body)
	b.release()
	b.body = next
}

func (b *assetBuffer) release() {
	n := cap(b.body)
	b.body = nil
	if n > 0 {
		bufferedAssetBytes.Add(-int64(n))
	}
}

func (b *assetBuffer) Write(data []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	if len(data) > maxAssetBytes-b.written || (b.hasLength && len(data) > b.declared-b.written) {
		b.abort(http.StatusBadGateway)
	}
	b.written += len(data)
	if b.head {
		return len(data), nil
	}
	if len(data) > cap(b.body)-len(b.body) {
		b.grow(min(maxAssetBytes, max(2*cap(b.body), len(b.body)+len(data))))
	}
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
	b.WriteHeader(http.StatusOK)
	return b.rejected == 0 && (b.head || !b.hasLength || b.declared == b.written)
}

// WailsAssets commits only complete responses to the Wails AssetServer.
// The outer writer may be a contentTypeSniffer with no optional methods.
func WailsAssets(upstream http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := assetBuffer{header: make(http.Header), head: r.Method == http.MethodHead}
		// The proxy's request slot ends when receive returns. Wails can
		// still block in either WriteHeader or Write while holding the body.
		defer b.release()
		if !b.receive(upstream, r) {
			status := b.rejected
			if status == 0 {
				status = http.StatusBadGateway
			}
			if b.head {
				w.WriteHeader(status)
			} else {
				http.Error(w, "assets unavailable", status)
			}
			return
		}
		for name, values := range b.header {
			w.Header()[name] = values
		}
		if b.status != 0 {
			w.WriteHeader(b.status)
		}
		if !b.head && len(b.body) > 0 {
			_, _ = w.Write(b.body)
		}
	})
}
