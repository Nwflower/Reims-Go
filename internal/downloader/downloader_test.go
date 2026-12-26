package downloader

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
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

func TestCNKLResumeChecksMarkedChunks(t *testing.T) {
	// The last chunk ends in zero so extending a truncated file first would
	// make its digest match, hiding the missing byte.
	payload := []byte("abcdefghijk\x00")
	for _, tc := range []struct {
		name      string
		mask      []bool
		corruptAt int
		truncated bool
		wantGets  [3]int32
	}{
		{"all marked", []bool{true, true, true}, 2, false, [3]int32{1, 0, 0}},
		{"partial", []bool{true, false, true}, 2, false, [3]int32{1, 1, 0}},
		{"no checkpoint", nil, 6, false, [3]int32{0, 1, 1}},
		{"truncated", []bool{true, true, true}, -1, true, [3]int32{0, 0, 1}},
		{"clean", []bool{true, true, true}, -1, false, [3]int32{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets [3]atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for i := range gets {
					if r.Header.Get("Range") == fmt.Sprintf("bytes=%d-%d", 4*i, 4*i+3) {
						gets[i].Add(1)
						http.ServeContent(w, r, "payload", time.Time{}, bytes.NewReader(payload))
						return
					}
				}
				t.Errorf("unexpected Range %q", r.Header.Get("Range"))
				http.Error(w, "unexpected range", http.StatusBadRequest)
			}))
			defer srv.Close()

			const header = "HEAD"
			want := append([]byte(header), payload...)
			if !tc.truncated {
				want = append(want, "TAIL"...)
			}
			initial := bytes.Clone(want)
			if tc.corruptAt >= 0 {
				initial[len(header)+tc.corruptAt] ^= 1
			}
			if tc.truncated {
				initial = initial[:len(initial)-1]
			}
			dest := filepath.Join(t.TempDir(), "container")
			if err := os.WriteFile(dest, initial, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.mask != nil {
				saveResumeState(dest, srv.URL, int64(len(header)), int64(len(payload)), tc.mask)
				if _, err := os.Stat(statePath(dest)); err != nil {
					t.Fatal(err)
				}
			}
			dl := NewParallelDownloader(func() ParallelOptions {
				return ParallelOptions{Connections: 2, MaxRetries: 1}
			})
			if err := dl.Download(context.Background(), Request{
				URL: srv.URL, DestPath: dest, DestOffset: int64(len(header)),
				ExpectedSize: int64(len(payload)), IntegrityBytes: buildTestCNKL(payload, 4), Resume: true,
			}, nil); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("container %q, want %q (err=%v)", got, want, err)
			}
			for i, n := range tc.wantGets {
				if got := gets[i].Load(); got != n {
					t.Errorf("chunk %d fetched %d times, want %d", i, got, n)
				}
			}
			if _, err := os.Stat(statePath(dest)); !os.IsNotExist(err) {
				t.Errorf("checkpoint after success: %v", err)
			}
		})
	}
}

func TestCNKLResumeCanceledBeforeExtendingPartial(t *testing.T) {
	const url = "https://example.invalid/payload"
	payload := []byte("abc\x00")
	partial := payload[:3]
	dest := filepath.Join(t.TempDir(), "partial")
	if err := os.WriteFile(dest, partial, 0o600); err != nil {
		t.Fatal(err)
	}
	saveResumeState(dest, url, 0, int64(len(payload)), []bool{true})
	if _, err := os.Stat(statePath(dest)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dl := NewParallelDownloader(nil)
	err := dl.Download(ctx, Request{
		URL: url, DestPath: dest, IntegrityBytes: buildTestCNKL(payload, len(payload)), Resume: true,
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Download error %v, want context cancellation", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, partial) {
		t.Fatalf("partial file %q, want %q (err=%v)", got, partial, err)
	}
}

func TestSerialFallbackRegionLength(t *testing.T) {
	for _, tc := range []struct {
		name          string
		probeSize     string
		body          string
		contentLength string
		expected      int64
		offset        int64
		wantFile      string
		wantError     string
	}{
		{name: "short", probeSize: "4", body: "abc", offset: 1, wantFile: "Labc.R", wantError: "short download: got 3 bytes, want 4"},
		{name: "long", probeSize: "4", body: "abcde", offset: 1, wantFile: "LabcdR", wantError: "download exceeds 4 bytes"},
		{name: "exact", probeSize: "4", body: "abcd", offset: 1, wantFile: "LabcdR"},
		{name: "known empty", probeSize: "0", body: "", offset: 1, wantFile: "L....R"},
		{name: "known empty with excess", probeSize: "0", body: "a", offset: 1, wantFile: "L....R", wantError: "download exceeds 0 bytes"},
		{name: "expected nonempty", probeSize: "0", expected: 4, offset: 1, wantFile: "L....R", wantError: "remote size 0 != expected size 4"},
		{name: "caller size", body: "abcde", expected: 4, offset: 1, wantFile: "LabcdR", wantError: "download exceeds 4 bytes"},
		{name: "unknown", probeSize: "*", body: "abcde", wantFile: "abcde"},
		{name: "unknown at offset rejected", probeSize: "*", body: "abcde", offset: 1, wantFile: "L....R", wantError: "requires known length"},
		{name: "GET supplies length", body: "abcd", contentLength: "4", offset: 1, wantFile: "LabcdR"},
		{name: "GET ends early", body: "abc", contentLength: "4", offset: 1, wantFile: "Labc.R", wantError: "unexpected EOF"},
		{name: "whole file", probeSize: "4", body: "abcd", wantFile: "abcd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == "bytes=0-0" {
					switch tc.probeSize {
					case "0":
						w.Header().Set("Content-Length", "0")
					case "":
						w.(http.Flusher).Flush()
						_, _ = w.Write([]byte("probe"))
					default:
						w.Header().Set("Content-Range", "bytes 0-0/"+tc.probeSize)
						w.WriteHeader(http.StatusPartialContent)
						_, _ = w.Write([]byte("a"))
					}
					return
				}
				if tc.contentLength != "" {
					w.Header().Set("Content-Length", tc.contentLength)
				} else {
					w.(http.Flusher).Flush()
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			dest := filepath.Join(t.TempDir(), "dest")
			if err := os.WriteFile(dest, []byte("L....R"), 0o600); err != nil {
				t.Fatal(err)
			}
			dl := NewParallelDownloader(func() ParallelOptions {
				return ParallelOptions{Connections: 1}
			})
			err := dl.Download(context.Background(), Request{
				URL: srv.URL, DestPath: dest, DestOffset: tc.offset, ExpectedSize: tc.expected,
			}, nil)
			if tc.wantError == "" && err != nil {
				t.Fatalf("Download failed: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("Download error %v, want %q", err, tc.wantError)
			}
			got, err := os.ReadFile(dest)
			if err != nil || string(got) != tc.wantFile {
				t.Fatalf("file %q, want %q (err=%v)", got, tc.wantFile, err)
			}
		})
	}
}

func TestSerialDownloadUsesConsistentIdentityEncoding(t *testing.T) {
	plain := bytes.Repeat([]byte("reims-go-serial-payload-"), 64)
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	compressed := gzBuf.Bytes()

	var encodings []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ae := r.Header.Get("Accept-Encoding")
		encodings = append(encodings, ae)
		if !strings.EqualFold(strings.TrimSpace(ae), "identity") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(compressed)))
			_, _ = w.Write(compressed)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(plain)))
		_, _ = w.Write(plain)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "payload.bin")
	dl := NewParallelDownloader(func() ParallelOptions {
		return ParallelOptions{Connections: 1}
	})
	if err := dl.Download(context.Background(), Request{URL: srv.URL, DestPath: dest}, nil); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if len(encodings) != 2 || encodings[0] != "identity" || encodings[1] != "identity" {
		t.Fatalf("Accept-Encoding headers = %v, want [identity identity]", encodings)
	}
	got, err := os.ReadFile(dest)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("downloaded %d bytes (err=%v), want %d plain bytes", len(got), err, len(plain))
	}
}

func TestParallelResumeTruncatesOversizedPartial(t *testing.T) {
	payload := bytes.Repeat([]byte("reims-resume-shrink-"), 1024)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	clBytes := buildTestCNKL(payload, 4096)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "payload.bin", time.Time{}, bytes.NewReader(payload))
	}))
	defer srv.Close()

	dl := NewParallelDownloader(func() ParallelOptions {
		return ParallelOptions{
			Connections:  2,
			ProxyMode:    ProxyModeDirect,
			ChunkSize:    4096,
			StallTimeout: 5 * time.Second,
			MaxRetries:   2,
		}
	})

	for _, tc := range []struct {
		name string
		req  func(dest string) Request
	}{
		{
			name: "cnkl_verified_prefix_with_trailing_bytes",
			req: func(dest string) Request {
				return Request{
					URL:            srv.URL,
					DestPath:       dest,
					ExpectedSize:   int64(len(payload)),
					IntegrityBytes: clBytes,
					Resume:         true,
				}
			},
		},
		{
			name: "range_sha256_with_trailing_bytes",
			req: func(dest string) Request {
				return Request{
					URL:            srv.URL,
					DestPath:       dest,
					ExpectedSize:   int64(len(payload)),
					ExpectedSHA256: wantSHA,
					Resume:         true,
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "asset.dmg.part")
			oversized := append(append([]byte(nil), payload...), bytes.Repeat([]byte("X"), 4096)...)
			if err := os.WriteFile(dest, oversized, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := dl.Download(context.Background(), tc.req(dest), nil); err != nil {
				t.Fatalf("Download: %v", err)
			}
			got, err := os.ReadFile(dest)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("downloaded file size = %d, want %d", len(got), len(payload))
			}
		})
	}
}

func TestSerialFallbackAbortsOnStallTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			// Signal no range support and unknown (chunked) length so ParallelDownloader
			// falls back to downloadSerial.
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write([]byte("probe"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial-bytes"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "stalled.bin")
	dl := NewParallelDownloader(func() ParallelOptions {
		return ParallelOptions{
			Connections:  4,
			ProxyMode:    ProxyModeDirect,
			StallTimeout: 150 * time.Millisecond,
		}
	})

	start := time.Now()
	err := dl.Download(context.Background(), Request{
		URL:      srv.URL + "/stalled.bin",
		DestPath: dest,
	}, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected stalled serial download to fail, got nil")
	}
	if !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("expected stall error, got: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("serial stall timeout took %v, expected ~150ms", elapsed)
	}
}

func TestSerialFallbackAllowsSlowSteadyProgress(t *testing.T) {
	chunks := []string{"aaaa", "bbbb", "cccc", "dddd"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write([]byte("probe"))
			return
		}
		w.WriteHeader(http.StatusOK)
		f, _ := w.(http.Flusher)
		for _, c := range chunks {
			_, _ = w.Write([]byte(c))
			if f != nil {
				f.Flush()
			}
			time.Sleep(60 * time.Millisecond)
		}
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "steady.bin")
	dl := NewParallelDownloader(func() ParallelOptions {
		return ParallelOptions{
			Connections:  1,
			ProxyMode:    ProxyModeDirect,
			StallTimeout: 250 * time.Millisecond,
		}
	})
	if err := dl.Download(context.Background(), Request{
		URL:      srv.URL + "/steady.bin",
		DestPath: dest,
	}, nil); err != nil {
		t.Fatalf("slow steady serial download failed: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "aaaabbbbccccdddd" {
		t.Fatalf("file = %q (err=%v), want aaaabbbbccccdddd", got, err)
	}
}
