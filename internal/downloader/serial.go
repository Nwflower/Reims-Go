package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// startStallWatchdog cancels reqCtx if no bytes arrive within stallTimeout.
func startStallWatchdog(reqCtx context.Context, cancel context.CancelFunc, stallTimeout time.Duration) (touch func(), stalled func() bool, stop func()) {
	if stallTimeout <= 0 {
		return func() {}, func() bool { return false }, func() {}
	}
	var (
		lastRead    atomic.Int64
		stalledFlag atomic.Bool
		stopOnce    sync.Once
	)
	lastRead.Store(time.Now().UnixNano())
	watchDone := make(chan struct{})
	tick := stallTimeout / 4
	if tick > time.Second {
		tick = time.Second
	}
	if tick < 10*time.Millisecond {
		tick = 10 * time.Millisecond
	}
	go func() {
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		for {
			select {
			case <-watchDone:
				return
			case <-reqCtx.Done():
				return
			case now := <-ticker.C:
				if now.Sub(time.Unix(0, lastRead.Load())) >= stallTimeout {
					stalledFlag.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	return func() { lastRead.Store(time.Now().UnixNano()) },
		func() bool { return stalledFlag.Load() },
		func() { stopOnce.Do(func() { close(watchDone) }) }
}

func newDownloadHTTPRequest(ctx context.Context, url string, headers map[string]string) (*http.Request, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("User-Agent", "reims-go")
	hreq.Header.Set("Accept-Encoding", "identity")
	for k, v := range headers {
		hreq.Header.Set(k, v)
	}
	return hreq, nil
}

func downloadSerial(ctx context.Context, client *http.Client, req Request, total int64, stallTimeout time.Duration, onProgress func(Progress)) error {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	hreq, err := newDownloadHTTPRequest(reqCtx, req.URL, req.Headers)
	if err != nil {
		return err
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", req.URL, resp.StatusCode)
	}
	if total < 0 {
		total = resp.ContentLength
	}
	if req.DestOffset > 0 && total < 0 {
		return errors.New("serial download to non-zero offset requires known length")
	}
	var body io.Reader = resp.Body
	if total >= 0 {
		body = io.LimitReader(resp.Body, total)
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

	touch, stalled, stopWatch := startStallWatchdog(reqCtx, cancel, stallTimeout)
	defer stopWatch()

	buf := make([]byte, 256*1024)
	var done int64
	last := time.Now()
	start := last
	for {
		n, rerr := body.Read(buf)
		if n > 0 {
			touch()
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if now := time.Now(); now.Sub(last) >= 200*time.Millisecond {
				var bps float64
				if dt := now.Sub(start).Seconds(); dt > 0 {
					bps = float64(done) / dt
				}
				onProgress(Progress{Done: done, Total: max(total, 0), SpeedBPS: bps, Connections: 1})
				last = now
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			if stalled() && ctx.Err() == nil {
				return fmt.Errorf("serial download stalled for %v", stallTimeout)
			}
			return rerr
		}
	}
	if total >= 0 {
		if done != total {
			return fmt.Errorf("short download: got %d bytes, want %d", done, total)
		}
		var extra [1]byte
		if _, err := io.ReadFull(resp.Body, extra[:]); err == nil {
			return fmt.Errorf("download exceeds %d bytes", total)
		} else if !errors.Is(err, io.EOF) {
			if stalled() && ctx.Err() == nil {
				return fmt.Errorf("serial download stalled for %v", stallTimeout)
			}
			return err
		}
	}
	stopWatch()
	if req.ExpectedSHA256 != "" {
		if err := verifyRegionSHA256(f, req.DestOffset, done, req.ExpectedSHA256); err != nil {
			return err
		}
	}
	onProgress(Progress{Done: done, Total: max(total, done), Connections: 1})
	return nil
}
