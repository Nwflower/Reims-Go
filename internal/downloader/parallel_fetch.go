package downloader

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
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

	hreq, err := newDownloadHTTPRequest(reqCtx, req.URL, headers)
	if err != nil {
		return err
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
	first, last, total, ok := ContentRange(resp)
	if !ok || first != ch.Offset || last != end || (req.ExpectedSize > 0 && total != req.ExpectedSize) {
		return fmt.Errorf("unexpected Content-Range %q for bytes %d-%d", resp.Header.Values("Content-Range"), ch.Offset, end)
	}

	touch, stalled, stopWatch := startStallWatchdog(reqCtx, cancel, stallTimeout)
	defer stopWatch()

	var off int
	for off < len(dst) {
		n, rerr := resp.Body.Read(dst[off:])
		if n > 0 {
			touch()
			off += n
			onBytes(int64(n))
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && off == len(dst) {
				break
			}
			if stalled() && ctx.Err() == nil {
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
	hreq.Header.Set("Accept-Encoding", "identity")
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
		if first, last, total, ok := ContentRange(resp); ok && first == 0 && last == 0 {
			return total, true, nil
		}
		return -1, false, nil
	case http.StatusOK:
		if ce := strings.TrimSpace(resp.Header.Get("Content-Encoding")); ce != "" && !strings.EqualFold(ce, "identity") {
			return -1, false, nil
		}
		return resp.ContentLength, false, nil
	default:
		return 0, false, fmt.Errorf("probe %s: HTTP %d", rawURL, resp.StatusCode)
	}
}

// ContentRange validates one byte range with a known representation size.
// Callers must also match the returned interval to the requested range.
func ContentRange(resp *http.Response) (first, last, total int64, ok bool) {
	values := resp.Header.Values("Content-Range")
	if len(values) != 1 {
		return 0, 0, 0, false
	}
	span, hasUnit := strings.CutPrefix(values[0], "bytes ")
	bounds, size, hasSize := strings.Cut(span, "/")
	start, end, hasEnd := strings.Cut(bounds, "-")
	if !hasUnit || !hasSize || !hasEnd {
		return 0, 0, 0, false
	}
	a, errA := strconv.ParseUint(start, 10, 63)
	b, errB := strconv.ParseUint(end, 10, 63)
	n, errN := strconv.ParseUint(size, 10, 63)
	if errA != nil || errB != nil || errN != nil || a > b || b >= n {
		return 0, 0, 0, false
	}
	return int64(a), int64(b), int64(n), resp.ContentLength < 0 || resp.ContentLength == int64(b-a+1)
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
