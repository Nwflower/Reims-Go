package goldengate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func buildTestOCTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestIPSWBridgeServerRoutesAndRange(t *testing.T) {
	tmp := t.TempDir()
	srcFile := filepath.Join(tmp, "sample.bin")
	if err := os.WriteFile(srcFile, []byte("0123456789abcdef"), 0o644); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		_, _ = w.Write([]byte("proxied-payload"))
	}))
	defer upstream.Close()

	var mu sync.Mutex
	var gotPct int
	var gotMsg string
	uploadDest := filepath.Join(tmp, "out", "gg-oc.tar.gz")

	srv, err := startIPSWBridgeServer(
		map[string]string{"/source.ipsw": srcFile},
		map[string][]byte{},
		map[string]string{"deadbeef": upstream.URL + "/item"},
		uploadDest,
		func(port int, token string) []byte {
			return []byte(fmt.Sprintf("#!/bin/bash\n# port=%d token=%s\n", port, token))
		},
		func(pct int, msg string) {
			mu.Lock()
			gotPct = pct
			gotMsg = msg
			mu.Unlock()
		},
	)
	if err != nil {
		t.Fatalf("startIPSWBridgeServer: %v", err)
	}
	defer srv.Close()

	base := fmt.Sprintf("http://127.0.0.1:%d", srv.port)
	authedBase := fmt.Sprintf("%s/t/%s", base, srv.authToken)
	c := newDownloadClient()

	// 1. Authenticated byte-range request on /source.ipsw
	req, _ := http.NewRequest(http.MethodGet, authedBase+"/source.ipsw", nil)
	req.Header.Set("Range", "bytes=4-7")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(body) != "4567" {
		t.Fatalf("range response = (%d, %q), want (206, %q)", resp.StatusCode, string(body), "4567")
	}

	// 2. Unauthenticated GET/POST requests must be rejected with 401 and never trigger activeCh/failCh.
	for _, tc := range []struct {
		method, url, payload string
	}{
		{http.MethodGet, base + "/bootstrap.sh", ""},
		{http.MethodGet, base + "/guest_assemble_driver.py", ""},
		{http.MethodGet, base + "/source.ipsw", ""},
		{http.MethodGet, base + "/sha256/DEADBEEF", ""},
		{http.MethodGet, base + "/t/wrong-token/bootstrap.sh", ""},
		{http.MethodPost, base + "/progress", `{"pct":-1,"message":"spoofed"}`},
		{http.MethodPost, base + "/t/wrong-token/progress", `{"pct":-1,"message":"spoofed"}`},
		{http.MethodPost, base + "/upload-oc", "not-a-tar"},
	} {
		var r *http.Request
		if tc.method == http.MethodPost {
			r, _ = http.NewRequest(tc.method, tc.url, bytes.NewBufferString(tc.payload))
		} else {
			r, _ = http.NewRequest(tc.method, tc.url, nil)
		}
		resp, err := c.Do(r)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.url, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d, want 401", tc.method, tc.url, resp.StatusCode)
		}
	}
	select {
	case <-srv.activeCh:
		t.Fatal("unauthenticated GET unexpectedly closed activeCh")
	case msg := <-srv.failCh:
		t.Fatalf("unauthenticated POST /progress triggered failCh: %q", msg)
	default:
	}

	// 3. Authenticated memory route /t/<token>/bootstrap.sh
	resp, err = c.Get(authedBase + "/bootstrap.sh")
	if err != nil {
		t.Fatal(err)
	}
	memBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	wantBoot := fmt.Sprintf("#!/bin/bash\n# port=%d token=%s\n", srv.port, srv.authToken)
	if resp.StatusCode != http.StatusOK || string(memBody) != wantBoot {
		t.Fatalf("bootstrap = (%d, %q), want (200, %q)", resp.StatusCode, string(memBody), wantBoot)
	}

	// 4. Authenticated proxy SHA route
	resp, err = c.Get(authedBase + "/sha256/DEADBEEF")
	if err != nil {
		t.Fatal(err)
	}
	pBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(pBody) != "proxied-payload" {
		t.Fatalf("proxied = %q", string(pBody))
	}

	// 5. Authenticated progress
	resp, err = c.Post(authedBase+"/progress", "application/json", bytes.NewBufferString(`{"pct":55,"message":"working"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /progress failed: %v / %v", err, resp)
	}
	resp.Body.Close()
	mu.Lock()
	if gotPct != 55 || gotMsg != "working" {
		t.Fatalf("progress = (%d, %q)", gotPct, gotMsg)
	}
	mu.Unlock()

	// 6. Authenticated upload rejects malformed/traversal/missing-kext payloads without closing uploadCh.
	badBundles := [][]byte{
		[]byte("not-a-gzip"),
		buildTestOCTarGz(t, map[string]string{"../escape.txt": "bad", "Kexts/Lilu.kext/Contents/Info.plist": "<plist/>"}),
		buildTestOCTarGz(t, map[string]string{"Drivers/apfs.efi": "no-kexts"}),
		buildTestOCTarGz(t, map[string]string{
			"Kexts/Lilu.kext/Contents/Info.plist": "<plist/>",
			"kernel-patches.json":                 `[{"Enabled":true,"Find":"ZZZZ","Replace":"00"}]`,
		}),
	}
	for i, bad := range badBundles {
		resp, err := c.Post(authedBase+"/upload-oc", "application/gzip", bytes.NewReader(bad))
		if err != nil {
			t.Fatalf("bad bundle #%d POST error: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad bundle #%d status = %d, want 400", i, resp.StatusCode)
		}
		select {
		case <-srv.uploadCh:
			t.Fatalf("bad bundle #%d unexpectedly closed uploadCh", i)
		default:
		}
	}

	// 7. Authenticated valid OpenCore tarball succeeds and closes uploadCh.
	validTar := buildTestOCTarGz(t, map[string]string{
		"Drivers/apfs.efi":                    "apfs-driver",
		"Kexts/Lilu.kext/Contents/Info.plist": "<plist/>",
		"kernel-patches.json":                 `[{"Enabled":true,"Find":"aabb","Replace":"ccdd","Comment":"ok"}]`,
	})
	resp, err = c.Post(authedBase+"/upload-oc", "application/gzip", bytes.NewReader(validTar))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /upload-oc failed: %v / %v", err, resp)
	}
	resp.Body.Close()
	select {
	case <-srv.uploadCh:
	default:
		t.Fatal("expected uploadCh closed after valid POST /upload-oc")
	}
	gotUpload, err := os.ReadFile(uploadDest)
	if err != nil || !bytes.Equal(gotUpload, validTar) {
		t.Fatalf("uploaded file mismatch: err=%v len=%d want=%d", err, len(gotUpload), len(validTar))
	}
}
