package goldengate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

type bridgeProgressPayload struct {
	Pct     int    `json:"pct"`
	Message string `json:"message"`
}

// ipswBridgeServer exposes local files, memory blobs, transparent upstream
// Range proxying, progress reporting, and /upload-oc for Zero-Donor builds.
type ipswBridgeServer struct {
	port       int
	authToken  string
	ln         net.Listener
	srv        *http.Server
	client     *http.Client
	routes     map[string]string
	memRoutes  map[string][]byte
	proxySHAs  map[string]string
	uploadDest string
	onProgress func(pct int, msg string)

	activeOnce sync.Once
	activeCh   chan struct{}
	uploadOnce sync.Once
	uploadCh   chan struct{}
	failOnce   sync.Once
	failCh     chan string
}

func newBridgeAuthToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func startIPSWBridgeServer(
	routes map[string]string,
	memRoutes map[string][]byte,
	proxySHAs map[string]string,
	uploadDest string,
	bootstrapFn func(port int, token string) []byte,
	onProgress func(pct int, msg string),
) (*ipswBridgeServer, error) {
	token, err := newBridgeAuthToken()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	clonedMem := make(map[string][]byte, len(memRoutes)+1)
	for k, v := range memRoutes {
		clonedMem[k] = v
	}
	if bootstrapFn != nil {
		clonedMem["/bootstrap.sh"] = bootstrapFn(port, token)
	}
	b := &ipswBridgeServer{
		port:       port,
		authToken:  token,
		ln:         ln,
		client:     newDownloadClient(),
		routes:     routes,
		memRoutes:  clonedMem,
		proxySHAs:  proxySHAs,
		uploadDest: uploadDest,
		onProgress: onProgress,
		activeCh:   make(chan struct{}),
		uploadCh:   make(chan struct{}),
		failCh:     make(chan string, 1),
	}
	b.srv = &http.Server{
		Handler:           http.HandlerFunc(b.serveHTTP),
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		_ = b.srv.Serve(ln)
	}()
	return b, nil
}

func (b *ipswBridgeServer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = b.srv.Shutdown(ctx)
}

func (b *ipswBridgeServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		b.handlePost(w, r)
	case http.MethodGet, http.MethodHead:
		b.handleGetOrHead(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (b *ipswBridgeServer) authorizeRequest(r *http.Request) (string, bool) {
	reqPath := r.URL.Path
	var presented string
	if rest, ok := strings.CutPrefix(reqPath, "/t/"); ok {
		tok, tail, hasSlash := strings.Cut(rest, "/")
		if !hasSlash || tok == "" {
			return reqPath, false
		}
		presented = tok
		reqPath = "/" + tail
	} else if hdr := strings.TrimSpace(r.Header.Get("X-Bridge-Token")); hdr != "" {
		presented = hdr
	} else if q := strings.TrimSpace(r.URL.Query().Get("token")); q != "" {
		presented = q
	}
	if presented == "" || b.authToken == "" {
		return reqPath, false
	}
	if subtle.ConstantTimeCompare([]byte(presented), []byte(b.authToken)) != 1 {
		return reqPath, false
	}
	return reqPath, true
}

func (b *ipswBridgeServer) handlePost(w http.ResponseWriter, r *http.Request) {
	reqPath, authed := b.authorizeRequest(r)
	if !authed {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 256<<20))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch reqPath {
	case "/progress":
		b.activeOnce.Do(func() { close(b.activeCh) })
		var payload bridgeProgressPayload
		if json.Unmarshal(body, &payload) == nil {
			if payload.Pct < 0 {
				msg := strings.TrimSpace(payload.Message)
				if msg == "" {
					msg = "guest IPSW builder failed"
				}
				b.failOnce.Do(func() { b.failCh <- msg })
			} else if b.onProgress != nil {
				b.onProgress(payload.Pct, payload.Message)
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK\n"))
	case "/upload-oc":
		if err := validateOpenCoreBundleTarGz(body); err != nil {
			http.Error(w, "invalid OpenCore bundle: "+err.Error(), http.StatusBadRequest)
			return
		}
		b.activeOnce.Do(func() { close(b.activeCh) })
		if err := os.MkdirAll(filepath.Dir(b.uploadDest), 0o755); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := atomicfile.Write(b.uploadDest, body, 0o644); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		b.uploadOnce.Do(func() { close(b.uploadCh) })
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK\n"))
	default:
		http.NotFound(w, r)
	}
}

func (b *ipswBridgeServer) handleGetOrHead(w http.ResponseWriter, r *http.Request) {
	reqPath, authed := b.authorizeRequest(r)
	if b.authToken != "" && !authed {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if reqPath == "/bootstrap.sh" || reqPath == "/guest_assemble_driver.py" {
		b.activeOnce.Do(func() { close(b.activeCh) })
	}
	if blob, ok := b.memRoutes[reqPath]; ok {
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, filepath.Base(reqPath), time.Time{}, bytes.NewReader(blob))
		return
	}
	if filePath, ok := b.routes[reqPath]; ok {
		f, err := os.Open(filePath)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
		return
	}
	if sha, ok := strings.CutPrefix(reqPath, "/sha256/"); ok {
		if upURL, ok := b.proxySHAs[strings.ToLower(sha)]; ok {
			b.proxyUpstream(w, r, upURL)
			return
		}
	}
	http.NotFound(w, r)
}

func (b *ipswBridgeServer) proxyUpstream(w http.ResponseWriter, r *http.Request, rawURL string) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, rawURL, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	req.Header.Set("User-Agent", "ReimsGoldenGate/2.0")
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for _, hdr := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "Content-Type"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if w.Header().Get("Accept-Ranges") == "" {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, resp.Body)
	}
}
