package coreipc

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	assetHeader       = "X-Reims-Asset-Internal-Token"
	maxActiveRequests = 16
	transferTimeout   = 30 * time.Second
	// MaxAssetBodyBytes applies to both the streaming proxy and the Wails buffer.
	MaxAssetBodyBytes = 16 << 20
)

// Each side owns its own budget. Rotating endpoints must not reset it.
type assetLimits struct {
	once      sync.Once
	active    chan struct{}
	timeout   time.Duration
	bodyBytes int64
}

func (l *assetLimits) init() {
	l.once.Do(func() {
		if l.active == nil {
			l.active = make(chan struct{}, maxActiveRequests)
		}
		if l.timeout == 0 {
			l.timeout = transferTimeout
		}
		if l.bodyBytes == 0 {
			l.bodyBytes = MaxAssetBodyBytes
		}
	})
}

// NonBlockingResponseWriter marks an in-memory http.ResponseWriter whose Write
// never blocks on network/IPC I/O (such as Wails v2's buffered AssetServer
// writer or httptest.ResponseRecorder), allowing synchronous transfer even
// though it does not implement SetWriteDeadline.
type NonBlockingResponseWriter interface {
	http.ResponseWriter
	NonBlockingAssetWrite()
}

func (l *assetLimits) begin(w http.ResponseWriter, r *http.Request) (*http.Request, func()) {
	l.init()
	select {
	case l.active <- struct{}{}:
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), l.timeout)
	var releaseOnce sync.Once
	done := func() {
		releaseOnce.Do(func() {
			cancel()
			<-l.active
		})
	}
	handedOff := false
	defer func() {
		if !handedOff {
			done()
		}
	}()
	// Context cancellation stops upstream reads, but cannot interrupt a
	// blocked downstream Write. Require a real write deadline unless the caller
	// explicitly supplies an in-memory NonBlockingResponseWriter.
	deadline, _ := ctx.Deadline()
	err := http.NewResponseController(w).SetWriteDeadline(deadline)
	if err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			if _, ok := w.(NonBlockingResponseWriter); ok {
				handedOff = true
				return r.WithContext(ctx), done
			}
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		return nil, nil
	}
	handedOff = true
	return r.WithContext(ctx), done
}

// Enforce the limit at the source too, including plugin handlers that stream
// without a Content-Length. Never forward the first excess byte as valid data.
type assetWriter struct {
	http.ResponseWriter
	ctx                 context.Context
	remaining           int64
	committed, rejected bool
}

func (w *assetWriter) WriteHeader(status int) {
	if w.committed {
		return
	}
	w.committed = status >= 200
	if n, err := strconv.ParseInt(w.Header().Get("Content-Length"), 10, 64); err == nil && n > w.remaining {
		w.rejected = true
		clear(w.Header())
		http.Error(w.ResponseWriter, "asset too large", http.StatusBadGateway)
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *assetWriter) Write(p []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	if w.rejected {
		return 0, ErrTooLarge
	}
	if w.ctx != nil {
		if err := w.ctx.Err(); err != nil {
			return 0, err
		}
	}
	if int64(len(p)) > w.remaining {
		panic(http.ErrAbortHandler)
	}
	n, err := w.ResponseWriter.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func (w *assetWriter) Flush() {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// AssetEndpoint must travel only over the authenticated IPC channel. Its
// token is fresh for each server, independent of IPC and browser URL tokens.
type AssetEndpoint struct {
	Address string
	Token   Token
}

func (AssetEndpoint) String() string      { return "[private asset endpoint]" }
func (ep AssetEndpoint) GoString() string { return ep.String() }

type AssetProxyServer struct {
	server *http.Server
	limits assetLimits
}

// Start binds a single server instance. Pass the existing plugin asset
// handler here so browser-facing URL authorization still runs in Core.
func (s *AssetProxyServer) Start(assets http.Handler) (AssetEndpoint, error) {
	var token Token
	token.Generate()
	return s.StartWithToken(assets, token)
}

// StartWithToken binds the capability inherited by this UI generation.
func (s *AssetProxyServer) StartWithToken(assets http.Handler, secret Token) (AssetEndpoint, error) {
	if assets == nil || s.server != nil || secret == (Token{}) {
		return AssetEndpoint{}, errors.New("coreipc: invalid asset server configuration")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return AssetEndpoint{}, errors.New("coreipc: cannot bind asset listener")
	}
	ep := AssetEndpoint{Address: l.Addr().String(), Token: secret}
	token := hex.EncodeToString(ep.Token[:])
	s.limits.init()
	s.server = &http.Server{
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            5 * time.Second,
		WriteTimeout:                 s.limits.timeout,
		IdleTimeout:                  30 * time.Second,
		MaxHeaderBytes:               32 << 10,
		ErrorLog:                     log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !assetMethod(w, r) {
				return
			}
			values := r.Header.Values(assetHeader)
			if r.Host != ep.Address || len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), []byte(token)) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			r.Header.Del(assetHeader)
			r, done := s.limits.begin(w, r)
			if done == nil {
				return
			}
			defer done()
			dst := &assetWriter{
				ResponseWriter: w,
				ctx:            r.Context(),
				remaining:      s.limits.bodyBytes,
			}
			assets.ServeHTTP(dst, r)
			if !dst.committed {
				dst.WriteHeader(http.StatusOK)
			}
		}),
	}
	go func() {
		defer l.Close()
		_ = s.server.Serve(l)
	}()
	return ep, nil
}

func (s *AssetProxyServer) Close() error { return s.server.Close() }

func assetMethod(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	w.WriteHeader(http.StatusMethodNotAllowed)
	return false
}

// AssetProxyHandler's zero value returns 503 until Update succeeds.
type AssetProxyHandler struct {
	upstream atomic.Pointer[AssetEndpoint]
	limits   assetLimits
}

// Update atomically rotates the target and secret. Invalid targets leave
// the previous pair intact. No DNS, proxy environment or redirects are used.
func (p *AssetProxyHandler) Update(ep AssetEndpoint) error {
	addr, err := netip.ParseAddrPort(ep.Address)
	if err != nil || addr.Port() == 0 || addr.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) ||
		addr.String() != ep.Address || ep.Token == (Token{}) {
		return ErrAuth
	}
	p.upstream.Store(&ep)
	return nil
}

var assetTransport = &http.Transport{
	DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	DisableCompression:    true,
	ResponseHeaderTimeout: 10 * time.Second,
	IdleConnTimeout:       30 * time.Second,
	MaxIdleConns:          16,
}

func (p *AssetProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !assetMethod(w, r) {
		return
	}
	ep := p.upstream.Load()
	if ep == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	r, done := p.limits.begin(w, r)
	if done == nil {
		return
	}
	defer done()
	// Build a new origin-form request. Never copy browser credentials, Host,
	// absolute URL authorities or arbitrary Connection-nominated headers.
	target := &url.URL{Scheme: "http", Host: ep.Address, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	out := (&http.Request{Method: r.Method, URL: target, Header: make(http.Header)}).WithContext(r.Context())
	for _, k := range []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
		if v := r.Header.Get(k); v != "" {
			out.Header.Set(k, v)
		}
	}
	out.Header.Set(assetHeader, hex.EncodeToString(ep.Token[:]))
	res, err := assetTransport.RoundTrip(out)
	if err != nil {
		http.Error(w, "assets unavailable", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	limit := p.limits.bodyBytes
	if res.ContentLength > limit {
		http.Error(w, "asset too large", http.StatusBadGateway)
		return
	}
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Encoding", "Content-Range", "Accept-Ranges", "Content-Security-Policy", "X-Content-Type-Options", "Cache-Control", "ETag", "Last-Modified", "Vary", "Allow"} {
		if values := res.Header.Values(k); len(values) > 0 {
			w.Header()[http.CanonicalHeaderKey(k)] = values
		}
	}
	w.WriteHeader(res.StatusCode)
	if r.Method != http.MethodHead {
		dst := &assetWriter{
			ResponseWriter: w,
			ctx:            r.Context(),
			remaining:      limit,
			committed:      true,
		}
		if _, err := io.Copy(dst, io.LimitReader(res.Body, limit+1)); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
