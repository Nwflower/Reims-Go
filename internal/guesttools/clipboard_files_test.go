package guesttools

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type clipUploadTestEntry struct {
	name string
	kind byte
	data string
}

func clipUploadTestArchive(t *testing.T, entries ...clipUploadTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, entry := range entries {
		kind := entry.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		hdr := &tar.Header{Name: entry.name, Typeflag: kind, Mode: 0o600, Size: int64(len(entry.data))}
		if kind == tar.TypeSymlink || kind == tar.TypeLink {
			hdr.Linkname = "file.txt"
		}
		if err := w.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type clipUploadTestClipboard struct {
	mu      sync.Mutex
	payload ClipPayload
	seq     uint32
}

func (c *clipUploadTestClipboard) SequenceNumber() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seq
}

func (c *clipUploadTestClipboard) ReadText() (string, error) {
	payload, err := c.Read()
	return string(payload.Data), err
}

func (c *clipUploadTestClipboard) Read() (ClipPayload, error) {
	payload, _, err := c.readClipboard(true, true)
	return payload, err
}

func (c *clipUploadTestClipboard) readClipboard(wantImage, wantFiles bool) (ClipPayload, uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	payload := c.payload
	if (!wantFiles && payload.Kind == ClipFiles) || (!wantImage && payload.Kind == ClipPNG) {
		payload = ClipPayload{}
	}
	return payload, c.seq, nil
}

func (c *clipUploadTestClipboard) WriteText(text string) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipText, Data: []byte(text)}, nil)
	return err
}

func (c *clipUploadTestClipboard) WritePNG(data []byte) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipPNG, Data: data}, nil)
	return err
}

func (c *clipUploadTestClipboard) writeClipboard(payload ClipPayload, base *uint32) (uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if base != nil && c.seq != *base {
		return c.seq, errClipboardConflict
	}
	c.payload = payload
	c.seq++
	return c.seq, nil
}

func clipUploadTestServer(t *testing.T) (*Server, *clipUploadTestClipboard, string) {
	t.Helper()
	clip := &clipUploadTestClipboard{seq: 7}
	srv := newClipboardTestServer(clip)
	policy := DefaultClipboardPolicy()
	policy.SyncFiles = true
	srv.SetGlobalClipboardPolicy(policy)
	stage := t.TempDir()
	srv.SetClipStagingDir(stage)
	return srv, clip, stage
}

func requireClipStageCount(t *testing.T, stage string, want int) {
	t.Helper()
	files, err := os.ReadDir(stage)
	if err != nil || len(files) != want {
		t.Fatalf("staged directories = %v, error = %v, want %d", files, err, want)
	}
}

func TestClipboardUploadStagesFilesAndClearsOnlyItsClipboard(t *testing.T) {
	srv, clip, stage := clipUploadTestServer(t)
	body := clipUploadTestArchive(t,
		clipUploadTestEntry{name: "你好:?", kind: tar.TypeDir},
		clipUploadTestEntry{name: "你好:?/readme.txt", data: "text"},
		clipUploadTestEntry{name: "hello.txt", data: "lowercase"},
		clipUploadTestEntry{name: "HELLO.TXT", data: "uppercase"},
		clipUploadTestEntry{name: "NUL.txt", data: "device name"},
		clipUploadTestEntry{name: "._ignored", data: "metadata"},
	)
	server := httptest.NewServer(http.HandlerFunc(srv.handleClipboard))
	defer server.Close()
	req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/clipboard", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer clipboard-test-token")
	req.Header.Set("Content-Type", "application/x-tar")
	req.Header.Set("X-Clip-Base-Seq", "7")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Clip-Seq") != "8" ||
		resp.Header.Get("X-Clip-Kind") != string(ClipFiles) {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, headers = %v, body = %q", resp.StatusCode, resp.Header, body)
	}
	payload, err := clip.Read()
	if err != nil || payload.Kind != ClipFiles || len(payload.Files) != 4 {
		t.Fatalf("host clipboard = %+v, error = %v", payload, err)
	}
	if !srv.isStagedClipboardFiles(payload.Files) {
		t.Fatal("guest paths not recognized as staged")
	}
	batch := filepath.Dir(payload.Files[0])
	names := []string{"你好__", "hello.txt", "HELLO (2).TXT", "_NUL.txt"}
	for i, name := range names {
		if payload.Files[i] != filepath.Join(batch, name) {
			t.Fatalf("path %d = %q, want %q", i, payload.Files[i], name)
		}
	}
	for name, want := range map[string]string{
		"你好__/readme.txt": "text", "hello.txt": "lowercase", "HELLO (2).TXT": "uppercase", "_NUL.txt": "device name",
	} {
		data, err := os.ReadFile(filepath.Join(batch, filepath.FromSlash(name)))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, error = %v", name, data, err)
		}
	}
	requireClipStageCount(t, stage, 1)
	get := clipboardRequest(t, srv, http.MethodGet, "?accept=files", "", "", nil)
	if get.Code != http.StatusNotModified {
		t.Fatalf("staged guest files returned as a host copy: %d %s", get.Code, get.Body)
	}
	srv.pruneExpiredClipStaging(time.Now().Add(clipboardBatchMaxAge))
	requireClipStageCount(t, stage, 1)
	if err := clip.WriteText("host copy"); err != nil {
		t.Fatal(err)
	}
	srv.pruneExpiredClipStaging(time.Now().Add(clipboardBatchMaxAge))
	requireClipStageCount(t, stage, 0)
	if text, _ := clip.ReadText(); text != "host copy" {
		t.Fatalf("cleanup replaced later host copy: %q", text)
	}

	res := clipboardRequest(t, srv, http.MethodPost, "", "application/x-tar", "9", body)
	if res.Code != http.StatusOK {
		t.Fatalf("second upload = %d %s", res.Code, res.Body)
	}
	srv.UnregisterVM("clipboard-test")
	requireClipStageCount(t, stage, 0)
	if payload, _ := clip.Read(); payload.Kind != ClipEmpty {
		t.Fatalf("stale clipboard after unregister: %+v", payload)
	}
}

func TestClipboardUploadRejectsInvalidArchivesAndKeepsClipboard(t *testing.T) {
	srv, clip, stage := clipUploadTestServer(t)
	policy := DefaultClipboardPolicy()
	policy.SyncFiles = true
	policy.MaxFileBytes = 1 << 20
	srv.SetGlobalClipboardPolicy(policy)
	raw := clipUploadTestArchive(t, clipUploadTestEntry{name: "valid.txt", data: "bytes"})
	tests := []struct {
		name string
		data []byte
		code int
	}{
		{"empty", clipUploadTestArchive(t), 400},
		{"relative traversal", clipUploadTestArchive(t, clipUploadTestEntry{name: "folder/../other", data: "bytes"}), 400},
		{"absolute", clipUploadTestArchive(t, clipUploadTestEntry{name: "/target", data: "bytes"}), 400},
		{"backslash", clipUploadTestArchive(t, clipUploadTestEntry{name: `folder\leaf`, data: "bytes"}), 400},
		{"symlink", clipUploadTestArchive(t, clipUploadTestEntry{name: "link", kind: tar.TypeSymlink}), 400},
		{"hardlink", clipUploadTestArchive(t, clipUploadTestEntry{name: "link", kind: tar.TypeLink}), 400},
		{"overdepth", clipUploadTestArchive(t, clipUploadTestEntry{name: strings.Repeat("folder/", maxClipboardArchiveDepth) + "leaf"}), 400},
		{"truncated", raw[:514], 400},
		{"file too large", clipUploadTestArchive(t, clipUploadTestEntry{name: "large", data: strings.Repeat("X", (1<<20)+1)}), 413},
		{"trailing data too large", append(bytes.Clone(raw), make([]byte, (1<<20)+clipboardArchiveOverhead)...), 413},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			res := clipboardRequest(t, srv, http.MethodPost, "", "application/x-tar", "7", test.data)
			if res.Code != test.code {
				t.Fatalf("upload = %d, want %d, body = %s", res.Code, test.code, res.Body)
			}
			requireClipStageCount(t, stage, 0)
			if seq := clip.SequenceNumber(); seq != 7 {
				t.Fatalf("invalid archive changed host clipboard sequence to %d", seq)
			}
		})
	}
}

type clipUploadMutationReader struct {
	once   sync.Once
	mutate func()
	reader io.Reader
}

func (r *clipUploadMutationReader) Read(p []byte) (int, error) {
	r.once.Do(r.mutate)
	return r.reader.Read(p)
}

func TestClipboardUploadRevalidatesSequenceAndRegistration(t *testing.T) {
	for _, scenario := range []string{"new host copy", "policy revoked and restored", "registration replaced"} {
		t.Run(scenario, func(t *testing.T) {
			srv, clip, stage := clipUploadTestServer(t)
			body := clipUploadTestArchive(t, clipUploadTestEntry{name: "valid.txt", data: "bytes"})
			mutate := func() {
				switch scenario {
				case "new host copy":
					if err := clip.WriteText("fresh host copy"); err != nil {
						t.Fatal(err)
					}
				case "policy revoked and restored":
					policy := DefaultClipboardPolicy()
					policy.SyncFiles = false
					srv.SetGlobalClipboardPolicy(policy)
					policy.SyncFiles = true
					srv.SetGlobalClipboardPolicy(policy)
				case "registration replaced":
					srv.RegisterVM(VMConfig{VMName: "clipboard-test", Token: "changed-token"})
				}
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/clipboard", &clipUploadMutationReader{reader: bytes.NewReader(body), mutate: mutate})
			req.Header.Set("Authorization", "Bearer clipboard-test-token")
			req.Header.Set("Content-Type", "application/x-tar")
			req.Header.Set("X-Clip-Base-Seq", "7")
			res := httptest.NewRecorder()
			srv.handleClipboard(res, req)
			if res.Code != http.StatusConflict {
				t.Fatalf("upload = %d %s", res.Code, res.Body)
			}
			if scenario == "new host copy" {
				if text, _ := clip.ReadText(); text != "fresh host copy" || res.Header().Get("X-Clip-Seq") != "8" {
					t.Fatalf("host copy = %q, headers = %v", text, res.Header())
				}
			}
			requireClipStageCount(t, stage, 0)
		})
	}
}

type clipUploadReadProbe struct {
	io.ReadCloser
	reads      int
	secondRead chan struct{}
}

func (r *clipUploadReadProbe) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 2 {
		close(r.secondRead)
	}
	return r.ReadCloser.Read(p)
}

func TestClipboardUploadCancelsStalledStreamOnPolicyWithdrawal(t *testing.T) {
	srv, clip, stage := clipUploadTestServer(t)
	body := clipUploadTestArchive(t, clipUploadTestEntry{name: "file", data: "contents"})
	secondRead := make(chan struct{})
	handlerDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &clipUploadReadProbe{ReadCloser: r.Body, secondRead: secondRead}
		srv.handleClipboard(w, r)
		close(handlerDone)
	}))
	defer server.Close()
	pr, pw := io.Pipe()
	defer pw.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/v1/clipboard", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer clipboard-test-token")
	req.Header.Set("Content-Type", "application/x-tar")
	req.Header.Set("X-Clip-Base-Seq", "7")
	clientDone := make(chan error, 1)
	go func() {
		resp, err := server.Client().Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		clientDone <- err
	}()
	go func() {
		if _, err := pw.Write(body[:512]); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()
	select {
	case <-secondRead:
	case err := <-clientDone:
		t.Fatalf("client returned before upload stalled: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("upload never reached second read")
	}
	policy := DefaultClipboardPolicy()
	policy.SyncFiles = false
	srv.SetGlobalClipboardPolicy(policy)
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("withdrawing permission did not interrupt the upload")
	}
	requireClipStageCount(t, stage, 0)
	if seq := clip.SequenceNumber(); seq != 7 {
		t.Fatalf("withdrawn upload changed the clipboard sequence to %d", seq)
	}
}

func TestClipboardUploadRetainsThreeRecentBatches(t *testing.T) {
	srv, clip, stage := clipUploadTestServer(t)
	body := clipUploadTestArchive(t, clipUploadTestEntry{name: "valid.txt", data: "bytes"})
	var dirs []string
	for i := 0; i < maxRetainedClipboardBatches+1; i++ {
		seq := strconv.FormatUint(uint64(clip.SequenceNumber()), 10)
		res := clipboardRequest(t, srv, http.MethodPost, "", "application/x-tar", seq, body)
		if res.Code != http.StatusOK {
			t.Fatalf("upload %d = %d %s", i, res.Code, res.Body)
		}
		payload, _ := clip.Read()
		dirs = append(dirs, filepath.Base(filepath.Dir(payload.Files[0])))
	}
	files, err := os.ReadDir(stage)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range files {
		got = append(got, entry.Name())
	}
	want := dirs[1:]
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("batches = %v, want %v", got, want)
	}
	srv.SetClipboardActive(false)
	requireClipStageCount(t, stage, 0)
}

func TestClipboardArchiveStreamCapsTrailingBytes(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	body := clipUploadTestArchive(t, clipUploadTestEntry{name: "accepted.txt"})
	body = append(body, make([]byte, clipboardArchiveOverhead)...)
	_, err = extractClipArchive(root, bytes.NewReader(body), 1)
	if !errors.Is(err, errClipArchiveTooLarge) {
		t.Fatalf("trailing stream overflow = %v", err)
	}
}

func TestClipboardArchiveSeparatesDuplicateDirectoryTrees(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	body := clipUploadTestArchive(t,
		clipUploadTestEntry{name: "./folder/", kind: tar.TypeDir},
		clipUploadTestEntry{name: "./folder/sub/first.txt", data: "first file"},
		clipUploadTestEntry{name: "./folder/sub/", kind: tar.TypeDir},
		clipUploadTestEntry{name: "./folder/", kind: tar.TypeDir},
		clipUploadTestEntry{name: "./folder/sub/", kind: tar.TypeDir},
		clipUploadTestEntry{name: "./folder/sub/second.txt", data: "second file"},
	)
	names, err := extractClipArchive(root, bytes.NewReader(body), 1<<20)
	if err != nil || !slices.Equal(names, []string{"folder", "folder (2)"}) {
		t.Fatalf("top names = %q, error = %v", names, err)
	}
	for name, want := range map[string]string{
		"folder/sub/first.txt": "first file", "folder (2)/sub/second.txt": "second file",
	} {
		data, err := root.ReadFile(name)
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, error = %v", name, data, err)
		}
	}
	if _, err := root.Stat("folder/sub/second.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second tree merged into first: %v", err)
	}
}
