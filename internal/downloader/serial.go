package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func downloadSerial(ctx context.Context, client *http.Client, req Request, total int64, onProgress func(Progress)) error {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
	if err != nil {
		return err
	}
	hreq.Header.Set("User-Agent", "reims-go")
	hreq.Header.Set("Accept-Encoding", "identity")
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
	buf := make([]byte, 256*1024)
	var done int64
	last := time.Now()
	start := last
	for {
		n, rerr := body.Read(buf)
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
				onProgress(Progress{Done: done, Total: max(total, 0), SpeedBPS: bps, Connections: 1})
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
	if total >= 0 {
		if done != total {
			return fmt.Errorf("short download: got %d bytes, want %d", done, total)
		}
		var extra [1]byte
		if _, err := io.ReadFull(resp.Body, extra[:]); err == nil {
			return fmt.Errorf("download exceeds %d bytes", total)
		} else if !errors.Is(err, io.EOF) {
			return err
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
