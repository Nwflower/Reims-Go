package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildTestCNKL(data []byte, chunkSize int) []byte {
	var entries [][]byte
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		sum := sha256.Sum256(data[off:end])
		entry := make([]byte, 36)
		binary.LittleEndian.PutUint32(entry[0:4], uint32(end-off))
		copy(entry[4:36], sum[:])
		entries = append(entries, entry)
	}
	hdr := make([]byte, 36)
	copy(hdr[0:4], "CNKL")
	binary.LittleEndian.PutUint32(hdr[4:8], 36)
	hdr[8] = 1 // version
	hdr[9] = 1 // SHA-256
	hdr[10] = 2
	binary.LittleEndian.PutUint64(hdr[12:20], uint64(len(entries)))
	binary.LittleEndian.PutUint64(hdr[20:28], 36)
	binary.LittleEndian.PutUint64(hdr[28:36], uint64(36+len(entries)*36))
	out := append([]byte{}, hdr...)
	for _, e := range entries {
		out = append(out, e...)
	}
	return out
}

func TestParseCNKLAndParallelRegionDownload(t *testing.T) {
	payload := bytes.Repeat([]byte("reims-go-parallel-chunk-data-"), 4000) // ~116 KB
	clBytes := buildTestCNKL(payload, 16*1024)

	var (
		inflight    atomic.Int32
		maxInflight atomic.Int32
		corruptOnce atomic.Bool
	)
	corruptOnce.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pkg.integrityDataV1":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(clBytes)
		case "/pkg":
			cur := inflight.Add(1)
			for {
				prev := maxInflight.Load()
				if cur <= prev || maxInflight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inflight.Add(-1)
			time.Sleep(25 * time.Millisecond)

			rng := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
			parts := strings.Split(rng, "-")
			start, _ := strconv.Atoi(parts[0])
			end, _ := strconv.Atoi(parts[1])
			chunk := append([]byte(nil), payload[start:end+1]...)
			// Corrupt the very first chunk attempt once to prove SHA-256 retry works.
			if start == 0 && corruptOnce.CompareAndSwap(true, false) {
				chunk[0] ^= 0xff
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(chunk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Pre-populate a synthetic container file with a 4096-byte header + trailing bytes
	// to verify DestOffset region writes never disturb surrounding bytes.
	dest := filepath.Join(t.TempDir(), "installer.img.part")
	header := bytes.Repeat([]byte{0xAA}, 4096)
	trailer := bytes.Repeat([]byte{0xBB}, 4096)
	// Also pre-write the first chunk validly to verify prefix resume skips it cleanly.
	initFile := make([]byte, 4096+len(payload)+4096)
	copy(initFile[:4096], header)
	copy(initFile[4096:4096+16*1024], payload[:16*1024])
	copy(initFile[4096+len(payload):], trailer)
	if err := os.WriteFile(dest, initFile, 0o644); err != nil {
		t.Fatal(err)
	}

	dl := NewParallelDownloader(func() ParallelOptions {
		return ParallelOptions{
			Connections:  4,
			ProxyMode:    ProxyModeDirect,
			StallTimeout: 5 * time.Second,
			MaxRetries:   3,
		}
	})
	var lastDone int64
	err := dl.Download(context.Background(), Request{
		URL:          srv.URL + "/pkg",
		IntegrityURL: srv.URL + "/pkg.integrityDataV1",
		DestPath:     dest,
		DestOffset:   4096,
		ExpectedSize: int64(len(payload)),
		Resume:       true,
		DirectHint:   true,
	}, func(p Progress) {
		lastDone = p.Done
	})
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if lastDone != int64(len(payload)) {
		t.Fatalf("final progress done=%d, want %d", lastDone, len(payload))
	}
	if maxInflight.Load() < 2 {
		t.Fatalf("expected concurrent range requests, maxInflight=%d", maxInflight.Load())
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:4096], header) {
		t.Fatal("header bytes before DestOffset were modified")
	}
	if !bytes.Equal(got[4096:4096+len(payload)], payload) {
		t.Fatal("downloaded payload bytes mismatch")
	}
	if !bytes.Equal(got[4096+len(payload):], trailer) {
		t.Fatal("trailer bytes after DestOffset+size were modified")
	}
	if _, err := os.Stat(statePath(dest)); !os.IsNotExist(err) {
		t.Fatalf("expected sidecar resume state to be cleaned up")
	}
}

func TestParallelGenericDownloadWithSHA256(t *testing.T) {
	payload := bytes.Repeat([]byte("generic-runtime-archive-"), 5000) // 120 KB
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		parts := strings.Split(strings.TrimPrefix(rng, "bytes="), "-")
		start, _ := strconv.Atoi(parts[0])
		end, _ := strconv.Atoi(parts[1])
		if end >= len(payload) {
			end = len(payload) - 1
		}
		chunk := payload[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(chunk)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "runtime.tar.zst")
	dl := NewParallelDownloader(func() ParallelOptions {
		return ParallelOptions{
			Connections:  4,
			ChunkSize:    16 * 1024,
			ProxyMode:    ProxyModeDirect,
			StallTimeout: 5 * time.Second,
		}
	})
	if err := dl.Download(context.Background(), Request{
		URL:            srv.URL + "/runtime.tar.zst",
		DestPath:       dest,
		ExpectedSize:   int64(len(payload)),
		ExpectedSHA256: wantHex,
		Resume:         true,
	}, nil); err != nil {
		t.Fatalf("generic parallel download failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded file mismatch (err=%v)", err)
	}
}
