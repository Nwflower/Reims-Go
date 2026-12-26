package downloader

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	DefaultConnections  = 16
	MaxConnections      = 32
	DefaultChunkSize    = 8 << 20 // 8 MiB when no Apple CNKL chunklist is present
	DefaultStallTimeout = 15 * time.Second
	DefaultMaxRetries   = 6
)

// ParallelOptions configures ParallelDownloader.
type ParallelOptions struct {
	ID           string
	Connections  int
	ProxyMode    string // "direct" | "auto" | "system"
	ChunkSize    int64
	StallTimeout time.Duration
	MaxRetries   int
}

// ParallelDownloader is a pure-Go multi-connection HTTP Range downloader with
// dynamic chunk scheduling, stall detection, Apple CNKL per-chunk SHA-256
// verification, and instant bitmap resumability.
type ParallelDownloader struct {
	optsFn func() ParallelOptions
}

// NewParallelDownloader creates a downloader whose options are resolved per
// download (so plugin setting changes take effect immediately on the next download).
func NewParallelDownloader(optsFn func() ParallelOptions) *ParallelDownloader {
	return &ParallelDownloader{optsFn: optsFn}
}

func (p *ParallelDownloader) options() ParallelOptions {
	var o ParallelOptions
	if p.optsFn != nil {
		o = p.optsFn()
	}
	if o.ID == "" {
		o.ID = "builtin.downloader.parallel"
	}
	if o.Connections <= 0 {
		o.Connections = DefaultConnections
	}
	if o.Connections > MaxConnections {
		o.Connections = MaxConnections
	}
	switch strings.ToLower(strings.TrimSpace(o.ProxyMode)) {
	case ProxyModeAuto:
		o.ProxyMode = ProxyModeAuto
	case ProxyModeSystem:
		o.ProxyMode = ProxyModeSystem
	default:
		o.ProxyMode = ProxyModeDirect
	}
	if o.ChunkSize <= 0 {
		o.ChunkSize = DefaultChunkSize
	}
	if o.StallTimeout <= 0 {
		o.StallTimeout = DefaultStallTimeout
	}
	if o.MaxRetries <= 0 {
		o.MaxRetries = DefaultMaxRetries
	}
	return o
}

func (p *ParallelDownloader) ID() string {
	return p.options().ID
}

// buildHTTPClient creates a dedicated HTTP/1.1 multi-connection client so each
// worker gets its own independent TCP socket (avoiding HTTP/2 single-connection
// head-of-line throttling on CDN edge nodes) and respects the configured proxy mode.
func buildHTTPClient(o ParallelOptions, rawURL string, directHint bool) *http.Client {
	useDirect := false
	switch o.ProxyMode {
	case ProxyModeDirect:
		useDirect = true
	case ProxyModeAuto:
		useDirect = directHint || IsAppleCDNHost(rawURL)
	case ProxyModeSystem:
		useDirect = false
	}

	var tr *http.Transport
	if useDirect {
		tr = &http.Transport{
			Proxy: nil, // Strict direct connection, bypassing env & Windows system proxy.
		}
	} else {
		tr = netproxy.NewTransport()
	}
	tr.DialContext = (&net.Dialer{
		Timeout:   20 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	tr.TLSHandshakeTimeout = 20 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.MaxIdleConns = o.Connections + 8
	tr.MaxIdleConnsPerHost = o.Connections + 8
	tr.MaxConnsPerHost = o.Connections + 8
	// Disable HTTP/2 multiplexing so concurrent range workers open distinct TCP connections.
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = make(map[string]func(authority string, c *tls.Conn) http.RoundTripper)
	return &http.Client{Transport: netproxy.WrapRoundTripper(tr)}
}

// Download fetches req.URL into req.DestPath (at req.DestOffset) using concurrent
// HTTP Range requests.
func (p *ParallelDownloader) Download(ctx context.Context, req Request, onProgress func(Progress)) error {
	if strings.TrimSpace(req.URL) == "" {
		return errors.New("download URL is empty")
	}
	if strings.TrimSpace(req.DestPath) == "" {
		return errors.New("destination path is empty")
	}
	if onProgress == nil {
		onProgress = func(Progress) {}
	}
	opts := p.options()
	client := buildHTTPClient(opts, req.URL, req.DirectHint)
	if req.SameOriginRedirects {
		client.CheckRedirect = CheckSameOriginRedirect
	}
	defer client.CloseIdleConnections()

	if err := os.MkdirAll(filepath.Dir(req.DestPath), 0o755); err != nil {
		return err
	}

	var (
		chunks    []ChunkSpec
		totalSize int64
	)
	if len(req.IntegrityBytes) > 0 {
		cl, err := ParseCNKL(req.IntegrityBytes)
		if err != nil {
			return err
		}
		if req.ExpectedSize > 0 && cl.TotalSize != req.ExpectedSize {
			return fmt.Errorf("chunklist size %d != expected size %d", cl.TotalSize, req.ExpectedSize)
		}
		chunks = cl.Chunks
		totalSize = cl.TotalSize
	} else if req.IntegrityURL != "" {
		cl, err := FetchCNKL(ctx, client, req.IntegrityURL, req.Headers)
		if err != nil {
			return err
		}
		if req.ExpectedSize > 0 && cl.TotalSize != req.ExpectedSize {
			return fmt.Errorf("chunklist size %d != expected size %d", cl.TotalSize, req.ExpectedSize)
		}
		chunks = cl.Chunks
		totalSize = cl.TotalSize
	} else {
		sz, rangeOK, err := probeRangeSupport(ctx, client, req.URL, req.Headers)
		if err != nil {
			return err
		}
		if req.ExpectedSize > 0 && sz >= 0 && sz != req.ExpectedSize {
			return fmt.Errorf("remote size %d != expected size %d", sz, req.ExpectedSize)
		}
		if sz < 0 && req.ExpectedSize > 0 {
			sz = req.ExpectedSize
		}
		if !rangeOK || sz <= opts.ChunkSize || opts.Connections <= 1 {
			return downloadSerial(ctx, client, req, sz, opts.StallTimeout, onProgress)
		}
		totalSize = sz
		chunks = splitEqualChunks(totalSize, opts.ChunkSize)
	}

	// Validate each range against the probed size or the integrity manifest.
	req.ExpectedSize = totalSize
	flags := os.O_CREATE | os.O_RDWR
	if !req.Resume && req.DestOffset == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(req.DestPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	doneMask, err := loadVerifiedChunks(ctx, f, req, chunks)
	if err != nil {
		return err
	}

	// Verify existing bytes before resizing a partial file; also trim stale trailing bytes on full-file resumes.
	if st, err := f.Stat(); err == nil && (st.Size() < req.DestOffset+totalSize || (req.DestOffset == 0 && st.Size() > totalSize)) {
		if err := f.Truncate(req.DestOffset + totalSize); err != nil {
			return err
		}
	}

	var completedBytes atomic.Int64
	pending := make([]ChunkSpec, 0, len(chunks))
	for i, ch := range chunks {
		if doneMask[i] {
			completedBytes.Add(ch.Size)
		} else {
			pending = append(pending, ch)
		}
	}

	workers := opts.Connections
	if len(pending) < workers {
		workers = len(pending)
	}
	if workers < 1 {
		// Everything already verified on disk.
		if req.ExpectedSHA256 != "" {
			if err := verifyRegionSHA256(f, req.DestOffset, totalSize, req.ExpectedSHA256); err != nil {
				_ = os.Remove(statePath(req.DestPath))
				return err
			}
		}
		_ = os.Remove(statePath(req.DestPath))
		onProgress(Progress{Done: totalSize, Total: totalSize, Connections: 0})
		return nil
	}

	var (
		inflightBytes atomic.Int64
		maskMu        sync.Mutex
		dirtyCount    int
		headersMu     sync.RWMutex
		curHeaders    = cloneHeaders(req.Headers)
		hdrGen        uint64
	)
	getHeaders := func() (map[string]string, uint64) {
		headersMu.RLock()
		cp := cloneHeaders(curHeaders)
		gen := hdrGen
		headersMu.RUnlock()
		return cp, gen
	}
	refreshHeaders := func(rctx context.Context, seenGen uint64) error {
		if req.RefreshHeaders == nil {
			return errors.New("no header refresher configured")
		}
		headersMu.Lock()
		defer headersMu.Unlock()
		if hdrGen != seenGen {
			// Another worker already refreshed the headers while we waited.
			return nil
		}
		next, err := req.RefreshHeaders(rctx)
		if err != nil {
			return err
		}
		for k, v := range next {
			curHeaders[k] = v
		}
		hdrGen++
		return nil
	}

	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	queue := make(chan ChunkSpec, len(pending))
	for _, ch := range pending {
		queue <- ch
	}
	close(queue)

	// Periodic progress + speed reporter.
	stopReport := make(chan struct{})
	reportDone := make(chan struct{})
	go func() {
		defer close(reportDone)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		type sample struct {
			at    time.Time
			bytes int64
		}
		var window []sample
		startBytes := completedBytes.Load()
		window = append(window, sample{at: time.Now(), bytes: startBytes})
		onProgress(Progress{Done: startBytes, Total: totalSize, Connections: workers})

		for {
			select {
			case <-stopReport:
				return
			case now := <-ticker.C:
				cur := completedBytes.Load() + inflightBytes.Load()
				if cur > totalSize {
					cur = totalSize
				}
				window = append(window, sample{at: now, bytes: cur})
				// Keep a 3-second sliding window for smooth, responsive MB/s readings.
				cutoff := now.Add(-3 * time.Second)
				for len(window) > 2 && window[1].at.Before(cutoff) {
					window = window[1:]
				}
				var bps float64
				if dt := now.Sub(window[0].at).Seconds(); dt > 0.15 {
					delta := cur - window[0].bytes
					if delta > 0 {
						bps = float64(delta) / dt
					}
				}
				onProgress(Progress{
					Done:        cur,
					Total:       totalSize,
					SpeedBPS:    bps,
					Connections: workers,
				})
			}
		}
	}()

	var (
		wg       sync.WaitGroup
		firstErr error
		errOnce  sync.Once
	)
	setErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 0)
			for ch := range queue {
				if dlCtx.Err() != nil {
					return
				}
				if int64(cap(buf)) < ch.Size {
					buf = make([]byte, ch.Size)
				} else {
					buf = buf[:ch.Size]
				}
				if err := fetchChunkWithRetry(dlCtx, client, req, ch, buf, opts, &inflightBytes, getHeaders, refreshHeaders); err != nil {
					setErr(err)
					return
				}
				if _, err := f.WriteAt(buf, req.DestOffset+ch.Offset); err != nil {
					setErr(fmt.Errorf("write chunk %d at %d: %w", ch.Index, req.DestOffset+ch.Offset, err))
					return
				}
				completedBytes.Add(ch.Size)
				maskMu.Lock()
				doneMask[ch.Index] = true
				dirtyCount++
				if dirtyCount >= 4 {
					cp := append([]bool(nil), doneMask...)
					dirtyCount = 0
					maskMu.Unlock()
					saveResumeState(req.DestPath, req.URL, req.DestOffset, totalSize, cp)
				} else {
					maskMu.Unlock()
				}
			}
		}()
	}

	wg.Wait()
	close(stopReport)
	<-reportDone

	if firstErr != nil {
		// Persist progress so the next attempt resumes instantaneously.
		maskMu.Lock()
		cp := append([]bool(nil), doneMask...)
		maskMu.Unlock()
		saveResumeState(req.DestPath, req.URL, req.DestOffset, totalSize, cp)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return firstErr
	}
	if ctx.Err() != nil {
		maskMu.Lock()
		cp := append([]bool(nil), doneMask...)
		maskMu.Unlock()
		saveResumeState(req.DestPath, req.URL, req.DestOffset, totalSize, cp)
		return ctx.Err()
	}

	if err := f.Sync(); err != nil {
		return err
	}
	if req.ExpectedSHA256 != "" {
		if err := verifyRegionSHA256(f, req.DestOffset, totalSize, req.ExpectedSHA256); err != nil {
			_ = os.Remove(statePath(req.DestPath))
			return err
		}
	}
	_ = os.Remove(statePath(req.DestPath))
	onProgress(Progress{Done: totalSize, Total: totalSize, Connections: workers})
	return nil
}

func loadVerifiedChunks(ctx context.Context, f *os.File, req Request, chunks []ChunkSpec) ([]bool, error) {
	doneMask := make([]bool, len(chunks))
	if req.Resume {
		loaded := loadResumeState(req.DestPath, req.URL, req.DestOffset, req.ExpectedSize, len(chunks))
		if loaded != nil {
			doneMask = loaded
		}
		if len(chunks) > 0 && chunks[0].HasHash {
			scanVerifiedChunks(ctx, f, req.DestOffset, chunks, doneMask, loaded == nil)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}

	return doneMask, nil
}
