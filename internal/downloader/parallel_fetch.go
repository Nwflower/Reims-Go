package downloader

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var errAuthExpired = errors.New("HTTP 401/403 authorization expired")

func cloneHeaders(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func fetchChunkWithRetry(
	ctx context.Context,
	client *http.Client,
	req Request,
	ch ChunkSpec,
	dst []byte,
	opts ParallelOptions,
	inflight *atomic.Int64,
	getHeaders func() (map[string]string, uint64),
	refreshHeaders func(context.Context, uint64) error,
) error {
	var lastErr error
	for attempt := 0; attempt < opts.MaxRetries; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var added int64
		hdrs, gen := getHeaders()
		err := fetchChunkOnce(ctx, client, req, ch, dst, opts.StallTimeout, hdrs, func(n int64) {
			added += n
			inflight.Add(n)
		})
		// Always roll back inflight counter (caller adds ch.Size to completedBytes on success).
		if added > 0 {
			inflight.Add(-added)
		}
		if err == nil {
			if ch.HasHash {
				sum := sha256.Sum256(dst)
				if sum != ch.SHA256 {
					lastErr = fmt.Errorf("chunk %d SHA-256 mismatch", ch.Index)
					continue
				}
			}
			return nil
		}
		if errors.Is(err, errAuthExpired) && req.RefreshHeaders != nil {
			if rerr := refreshHeaders(ctx, gen); rerr == nil {
				lastErr = err
				continue
			}
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Exponential backoff capped at 3s.
		backoff := time.Duration(250*(1<<min(attempt, 4))) * time.Millisecond
		if backoff > 3*time.Second {
			backoff = 3 * time.Second
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("chunk %d failed after %d retries: %w", ch.Index, opts.MaxRetries, lastErr)
}

func fetchChunkOnce(
	ctx context.Context,
	client *http.Client,
	req Request,
	ch ChunkSpec,
	dst []byte,
	stallTimeout time.Duration,
	headers map[string]string,
	onBytes func(int64),
) error {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	hreq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, req.URL, nil)
	if err != nil {
		return err
	}
	hreq.Header.Set("User-Agent", "reims-go")
	for k, v := range headers {
		hreq.Header.Set(k, v)
	}
	end := ch.Offset + ch.Size - 1
	hreq.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", ch.Offset, end))

	resp, err := client.Do(hreq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: HTTP %d", errAuthExpired, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("range request returned HTTP %d", resp.StatusCode)
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		wantPrefix := fmt.Sprintf("bytes %d-%d/", ch.Offset, end)
		if !strings.HasPrefix(cr, wantPrefix) {
			return fmt.Errorf("unexpected Content-Range %q (want prefix %q)", cr, wantPrefix)
		}
	}

	// Stall watchdog: cancel the request if no bytes arrive within stallTimeout.
	var lastRead atomic.Int64
	lastRead.Store(time.Now().UnixNano())
	watchDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-watchDone:
				return
			case <-reqCtx.Done():
				return
			case now := <-ticker.C:
				if now.Sub(time.Unix(0, lastRead.Load())) >= stallTimeout {
					cancel()
					return
				}
			}
		}
	}()
	defer close(watchDone)

	var off int
	for off < len(dst) {
		n, rerr := resp.Body.Read(dst[off:])
		if n > 0 {
			lastRead.Store(time.Now().UnixNano())
			off += n
			onBytes(int64(n))
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && off == len(dst) {
				break
			}
			if ctx.Err() == nil && reqCtx.Err() != nil {
				return fmt.Errorf("chunk %d stalled for %v", ch.Index, stallTimeout)
			}
			return rerr
		}
	}
	if int64(off) != ch.Size {
		return fmt.Errorf("short read for chunk %d: got %d, want %d", ch.Index, off, ch.Size)
	}
	return nil
}

func probeRangeSupport(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (size int64, rangeOK bool, err error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, false, err
	}
	hreq.Header.Set("User-Agent", "reims-go")
	hreq.Header.Set("Range", "bytes=0-0")
	for k, v := range headers {
		hreq.Header.Set(k, v)
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	switch resp.StatusCode {
	case http.StatusPartialContent:
		if total := parseContentRangeTotal(resp.Header.Get("Content-Range")); total > 0 {
			return total, true, nil
		}
		return 0, false, nil
	case http.StatusOK:
		return resp.ContentLength, false, nil
	default:
		return 0, false, fmt.Errorf("probe %s: HTTP %d", rawURL, resp.StatusCode)
	}
}

func parseContentRangeTotal(v string) int64 {
	_, after, ok := strings.Cut(strings.TrimSpace(v), "/")
	if !ok || after == "*" {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(after), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func splitEqualChunks(total, chunkSize int64) []ChunkSpec {
	var out []ChunkSpec
	var off int64
	for idx := 0; off < total; idx++ {
		sz := chunkSize
		if off+sz > total {
			sz = total - off
		}
		out = append(out, ChunkSpec{Index: idx, Offset: off, Size: sz})
		off += sz
	}
	return out
}

func (p *ParallelDownloader) downloadSerial(ctx context.Context, client *http.Client, req Request, total int64, onProgress func(Progress)) error {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
	if err != nil {
		return err
	}
	hreq.Header.Set("User-Agent", "reims-go")
	for k, v := range req.Headers {
		hreq.Header.Set(k, v)
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", req.URL, resp.StatusCode)
	}
	if total <= 0 && resp.ContentLength > 0 {
		total = resp.ContentLength
	}
	flags := os.O_CREATE | os.O_RDWR
	if req.DestOffset == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(req.DestPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if req.DestOffset > 0 {
		if _, err := f.Seek(req.DestOffset, io.SeekStart); err != nil {
			return err
		}
	}
	buf := make([]byte, 256*1024)
	var done int64
	last := time.Now()
	start := last
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if now := time.Now(); now.Sub(last) >= 200*time.Millisecond {
				var bps float64
				if dt := now.Sub(start).Seconds(); dt > 0 {
					bps = float64(done) / dt
				}
				onProgress(Progress{Done: done, Total: total, SpeedBPS: bps, Connections: 1})
				last = now
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	if req.ExpectedSHA256 != "" {
		if err := verifyRegionSHA256(f, req.DestOffset, done, req.ExpectedSHA256); err != nil {
			return err
		}
	}
	onProgress(Progress{Done: done, Total: max(total, done), Connections: 1})
	return nil
}
