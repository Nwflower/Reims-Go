//go:build windows

package guesttools

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsHDropWriteEncodingMatchesReadParser(t *testing.T) {
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "你好 📝.txt"), filepath.Join(dir, "folder")}
	raw, err := encodeHDropBytes(paths)
	if err != nil {
		t.Fatal(err)
	}
	if got := parseDropFilesBytes(raw); !slices.Equal(got, paths) {
		t.Fatalf("roundtrip paths = %q, want %q", got, paths)
	}
	if binary.LittleEndian.Uint32(raw[16:20]) != 1 || !bytes.Equal(raw[len(raw)-4:], make([]byte, 4)) {
		t.Fatalf("wide format or terminator missing: %x", raw)
	}
	for _, paths := range [][]string{nil, {"relative.txt"}, slices.Repeat(paths[:1], MaxClipboardFiles+1)} {
		if _, err := encodeHDropBytes(paths); err == nil {
			t.Fatal("invalid file list encoded successfully")
		}
	}
}

func TestClipboardWorkerUsesOneThreadAndWindow(t *testing.T) {
	type owner struct {
		thread uint32
		hwnd   uintptr
	}
	const jobs = 32
	results := make(chan owner, jobs)
	var wg sync.WaitGroup
	for range jobs {
		wg.Go(func() {
			if err := onClipboardThread(func(hwnd uintptr) error {
				results <- owner{windows.GetCurrentThreadId(), hwnd}
				return nil
			}); err != nil {
				t.Errorf("clipboard worker: %v", err)
			}
		})
	}
	wg.Wait()
	close(results)
	want := <-results
	if want.thread == 0 || want.hwnd == 0 {
		t.Fatalf("expected a thread and owner window, got %+v", want)
	}
	for got := range results {
		if got != want {
			t.Errorf("clipboard job ran on %+v, want %+v", got, want)
		}
	}
}

func TestWindowsClipboardSnapshotFormats(t *testing.T) {
	origPNG := makeSamplePNG(t, 1, 2, 3)
	dib, err := EncodePNGToDIB(origPNG)
	if err != nil {
		t.Fatal(err)
	}
	dibPNG, err := DecodeDIBToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	badPixels := bytes.Clone(origPNG)
	for off := len(pngMagic); off < len(badPixels); {
		size := int(binary.BigEndian.Uint32(badPixels[off:]))
		chunkEnd := off + 8 + size
		if string(badPixels[off+4:off+8]) == "IDAT" {
			badPixels[off+8] ^= 0xff
			binary.BigEndian.PutUint32(badPixels[chunkEnd:], crc32.ChecksumIEEE(badPixels[off+4:chunkEnd]))
			break
		}
		off = chunkEnd + 4
	}
	if _, ok := TrimPNG(badPixels); !ok {
		t.Fatal("corrupted pixels must leave PNG chunk structure intact")
	}
	if _, err := png.DecodeConfig(bytes.NewReader(badPixels)); err != nil {
		t.Fatalf("corrupted pixels must leave PNG config intact: %v", err)
	}
	oversizedPNG := bytes.Clone(origPNG)
	binary.BigEndian.PutUint32(oversizedPNG[16:20], 8192)
	binary.BigEndian.PutUint32(oversizedPNG[20:24], 4097)
	binary.BigEndian.PutUint32(oversizedPNG[29:33], crc32.ChecksumIEEE(oversizedPNG[12:29]))
	if _, err := decodeClipboardPNG(oversizedPNG); err == nil || !strings.Contains(err.Error(), "pixel count") {
		t.Fatalf("oversized PNG must fail the pixel check before decoding, got %v", err)
	}
	if _, ok := ValidatePNG(oversizedPNG); ok {
		t.Fatal("ValidatePNG accepted a PNG above the pixel limit")
	}
	const pngFormat = 0xc000
	const initialSeq = 15
	for _, tc := range []struct {
		name        string
		fixture     clipboardSnapshot
		want        ClipPayload
		wantFormats []uintptr
		wantOpens   int
		replace     bool
	}{
		{"text first", clipboardSnapshot{text: []uint16{'x', 0}, png: origPNG, kind: ClipText},
			ClipPayload{Kind: ClipText, Data: []byte("x")}, nil, 1, false},
		{"valid PNG skips DIB", clipboardSnapshot{text: []uint16{0}, png: append(bytes.Clone(origPNG), 0, 0), dib: dib},
			ClipPayload{Kind: ClipPNG, Data: origPNG}, []uintptr{pngFormat}, 1, false},
		{"DIB without PNG", clipboardSnapshot{dib: dib},
			ClipPayload{Kind: ClipPNG, Data: dibPNG}, []uintptr{cfDIB}, 1, false},
		{"bad PNG falls back to DIB", clipboardSnapshot{png: origPNG[:len(origPNG)-2], dib: dib},
			ClipPayload{Kind: ClipPNG, Data: dibPNG}, []uintptr{pngFormat, cfDIB}, 2, false},
		{"undecodable PNG pixels fall back to DIB", clipboardSnapshot{png: badPixels, dib: dib},
			ClipPayload{Kind: ClipPNG, Data: dibPNG}, []uintptr{pngFormat, cfDIB}, 2, false},
		{"oversized PNG falls back to DIB", clipboardSnapshot{png: oversizedPNG, dib: dib},
			ClipPayload{Kind: ClipPNG, Data: dibPNG}, []uintptr{pngFormat, cfDIB}, 2, false},
		{"replacement clipboard is not used as fallback", clipboardSnapshot{png: badPixels, dib: dib},
			ClipPayload{Kind: ClipEmpty}, []uintptr{pngFormat}, 2, true},
		{"empty text is representable", clipboardSnapshot{text: []uint16{0}, kind: ClipText},
			ClipPayload{Kind: ClipText}, nil, 1, false},
		{"unusable image is skipped", clipboardSnapshot{dib: []byte{1, 2}},
			ClipPayload{Kind: ClipEmpty}, []uintptr{cfDIB}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var formats []uintptr
			opens := 0
			seq := uint32(initialSeq)
			images := map[uintptr][]byte{pngFormat: tc.fixture.png, cfDIB: tc.fixture.dib}
			reader := clipboardSnapshotReader{
				withClipboard: func(read func() error) error {
					opens++
					if opens == 2 && tc.replace {
						seq++
					}
					return read()
				},
				sequence: func() uint32 { return seq },
				available: func(format uintptr) bool {
					return (format == cfUnicodeText && tc.fixture.text != nil) || images[format] != nil
				},
				readText: func() ([]uint16, error) { return tc.fixture.text, nil },
				readBytes: func(format uintptr, _ int) ([]byte, bool, error) {
					formats = append(formats, format)
					return images[format], false, nil
				},
			}
			snap, snapSeq, err := reader.read(true, false, pngFormat)
			if err != nil || snapSeq != initialSeq || snap.imageReadFailed != tc.replace {
				t.Fatalf("snapshot sequence %d, image read failed %t, error %v", snapSeq, snap.imageReadFailed, err)
			}
			if opens != tc.wantOpens || !slices.Equal(formats, tc.wantFormats) {
				t.Fatalf("opened %d times and read formats %v, want %d and %v", opens, formats, tc.wantOpens, tc.wantFormats)
			}
			got := snap.payload()
			if got.Kind != tc.want.Kind || !bytes.Equal(got.Data, tc.want.Data) {
				t.Fatalf("got %s (%d bytes), want %s (%d bytes)", got.Kind, len(got.Data), tc.want.Kind, len(tc.want.Data))
			}
		})
	}
}

func TestWindowsClipboardReadUsesSequenceCache(t *testing.T) {
	var cache clipboardCache
	seq := uint32(15)
	sequence := func() uint32 { return seq }
	pixels := makeSamplePNG(t, 1, 2, 3)
	dib, err := EncodePNGToDIB(pixels)
	if err != nil {
		t.Fatal(err)
	}
	want, err := DecodeDIBToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	readSnapshot := func(wantImage, _ bool) (clipboardSnapshot, uint32, error) {
		reads++
		if !wantImage {
			return clipboardSnapshot{kind: ClipEmpty}, seq, nil
		}
		return clipboardSnapshot{dib: dib}, seq, nil
	}
	for _, tc := range []struct {
		seq       uint32
		wantImage bool
		wantReads int
	}{
		{15, false, 1},
		{15, false, 1},
		{15, true, 2},
		{15, true, 2},
		{15, false, 2},
		{16, true, 3},
		{0, true, 4},
		{0, true, 5},
	} {
		seq = tc.seq
		got, gotSeq, err := cache.read(tc.wantImage, false, sequence, readSnapshot)
		if err != nil || gotSeq != seq || reads != tc.wantReads {
			t.Fatalf("read: sequence %d, reads %d, error %v, want sequence %d and reads %d", gotSeq, reads, err, seq, tc.wantReads)
		}
		if tc.wantImage {
			if got.Kind != ClipPNG || !bytes.Equal(got.Data, want) {
				t.Fatalf("expected intact PNG, got kind %q and %d bytes", got.Kind, len(got.Data))
			}
			got.Data[0] ^= 0xff
		} else if got.Kind != ClipEmpty {
			t.Fatalf("expected empty result without images, got %q", got.Kind)
		}
	}
}

type windowsClipboardSyncFixture struct {
	*memClipboard
	cache          clipboardCache
	snapshot       clipboardSnapshot
	reads, hashes  int
	sequenceChecks int
	lastPayload    ClipPayload
}

func (c *windowsClipboardSyncFixture) readClipboardForSync(wantImage, wantFiles bool) (ClipPayload, uint32, string, error) {
	payload, seq, hash, err := c.cache.readForSync(wantImage, wantFiles, func() uint32 {
		c.sequenceChecks++
		return c.SequenceNumber()
	}, func(wantImage, wantFiles bool) (clipboardSnapshot, uint32, error) {
		c.reads++
		snap := c.snapshot
		if !wantFiles {
			snap.files = nil
		}
		if !wantImage {
			snap.png, snap.dib = nil, nil
		}
		return snap, c.SequenceNumber(), nil
	}, func(payload ClipPayload) string {
		c.hashes++
		return payloadHash(payload)
	})
	c.lastPayload = payload
	return payload, seq, hash, err
}

func TestWindowsClipboardGETReusesLargePNG(t *testing.T) {
	var encoded bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 2048, 1536))); err != nil {
		t.Fatal(err)
	}
	data := encoded.Bytes()
	if len(data) < 10<<20 || len(data) > MaxClipboardBytes {
		t.Fatalf("unexpected PNG size: %d", len(data))
	}
	clip := &windowsClipboardSyncFixture{
		memClipboard: &memClipboard{seq: 7},
		snapshot:     clipboardSnapshot{png: data},
	}
	srv := newClipboardTestServer(clip)
	hash := payloadHash(ClipPayload{Kind: ClipPNG, Data: data})
	const imageQuery = "?accept=image"
	query := imageQuery + "&since=" + hash + "&since_seq=7"
	for _, suffix := range []string{"", "&wait=1", ""} {
		before := clip.sequenceChecks
		resp := clipboardRequest(t, srv, http.MethodGet, query+suffix, "", "", nil)
		if resp.Code != http.StatusNotModified || resp.Body.Len() != 0 ||
			resp.Header().Get("X-Clip-Seq") != "7" || resp.Header().Get("X-Clip-Hash") != hash ||
			resp.Header().Get("X-Clip-Kind") != string(ClipPNG) {
			t.Fatalf("unchanged GET: %d %v, %d body bytes", resp.Code, resp.Header(), resp.Body.Len())
		}
		if suffix != "" && clip.sequenceChecks-before < 2 {
			t.Fatal("long poll did not recheck the clipboard on timeout")
		}
		if clip.reads != 1 || clip.hashes != 1 || len(clip.lastPayload.Data) != len(data) ||
			&clip.lastPayload.Data[0] != &clip.cache.payload.Data[0] {
			t.Fatalf("unchanged GET: %d snapshot reads, %d hashes, %d payload bytes", clip.reads, clip.hashes, len(clip.lastPayload.Data))
		}
	}

	// The server uses the supplied hash without hashing the snapshot again.
	clip.cache.hash = "cached-hash"
	resp := clipboardRequest(t, srv, http.MethodGet, imageQuery+"&since=cached-hash", "", "", nil)
	if resp.Code != http.StatusNotModified || resp.Header().Get("X-Clip-Hash") != "cached-hash" {
		t.Fatalf("cached hash GET: %d %v", resp.Code, resp.Header())
	}
	for _, tc := range []struct {
		query      string
		syncImages bool
		maxBytes   int
	}{
		{"", true, len(data)},
		{imageQuery, true, len(data) - 1},
		{imageQuery, false, len(data)},
	} {
		policy := DefaultClipboardPolicy()
		policy.SyncImages = tc.syncImages
		policy.MaxImageBytes = tc.maxBytes
		srv.SetGlobalClipboardPolicy(policy)
		resp := clipboardRequest(t, srv, http.MethodGet, tc.query, "", "", nil)
		if resp.Code != http.StatusNotModified || resp.Body.Len() != 0 || resp.Header().Get("X-Clip-Hash") != "" {
			t.Fatalf("filtered GET: %d %v, %d body bytes", resp.Code, resp.Header(), resp.Body.Len())
		}
	}
	if clip.reads != 1 || clip.hashes != 1 {
		t.Fatalf("filtered GETs: %d snapshot reads, %d hashes", clip.reads, clip.hashes)
	}

	srv.SetGlobalClipboardPolicy(DefaultClipboardPolicy())
	next := makeSamplePNG(t, 4, 5, 6)
	clip.snapshot.png = next
	clip.seq++
	resp = clipboardRequest(t, srv, http.MethodGet, query, "", "", nil)
	if resp.Code != http.StatusOK || !bytes.Equal(resp.Body.Bytes(), next) || resp.Header().Get("X-Clip-Seq") != "8" ||
		resp.Header().Get("X-Clip-Hash") != payloadHash(ClipPayload{Kind: ClipPNG, Data: next}) ||
		clip.reads != 2 || clip.hashes != 2 {
		t.Fatalf("changed GET: %d %v, %d body bytes, %d snapshot reads, %d hashes", resp.Code, resp.Header(), resp.Body.Len(), clip.reads, clip.hashes)
	}
}

func TestWindowsClipboardGETUsesWrittenPNGCache(t *testing.T) {
	pixels := makeSamplePNG(t, 1, 2, 3)
	input := ClipPayload{Kind: ClipPNG, Data: append(bytes.Clone(pixels), 0, 0)}
	clip := &windowsClipboardSyncFixture{memClipboard: &memClipboard{seq: 7}}
	srv := newClipboardTestServer(clip)
	clip.cache.updateAfterWrite(input, 7, nil, clip.SequenceNumber)
	input.Data[0] ^= 0xff

	resp := clipboardRequest(t, srv, http.MethodGet, "?accept=image", "", "", nil)
	if resp.Code != http.StatusOK || !bytes.Equal(resp.Body.Bytes(), pixels) ||
		resp.Header().Get("X-Clip-Hash") != payloadHash(ClipPayload{Kind: ClipPNG, Data: pixels}) ||
		clip.reads != 0 || clip.hashes != 0 {
		t.Fatalf("written PNG GET: %d %v, %d body bytes, %d snapshot reads, %d hashes", resp.Code, resp.Header(), resp.Body.Len(), clip.reads, clip.hashes)
	}

	input.Data[0] ^= 0xff
	for _, tc := range []struct {
		seq uint32
		err error
	}{
		{7, errClipboardConflict},
		{6, nil},
		{0, nil},
	} {
		clip.cache.updateAfterWrite(input, 7, nil, clip.SequenceNumber)
		if !clip.cache.valid {
			t.Fatal("expected a valid cache before write failure")
		}
		clip.cache.updateAfterWrite(input, tc.seq, tc.err, clip.SequenceNumber)
		if clip.cache.valid || len(clip.cache.payload.Data) != 0 || clip.cache.hash != "" {
			t.Fatalf("write with sequence %d and error %v left a cached payload", tc.seq, tc.err)
		}
	}
}

func TestWindowsClipboardGETReusesFileCompanion(t *testing.T) {
	pixels := makeSamplePNG(t, 1, 2, 3)
	clip := &windowsClipboardSyncFixture{
		memClipboard: &memClipboard{seq: 7},
		snapshot:     clipboardSnapshot{files: []string{`\\server\share\blocked.txt`}, png: pixels},
	}
	srv := newClipboardTestServer(clip)
	imageHash := payloadHash(ClipPayload{Kind: ClipPNG, Data: pixels})
	for _, tc := range []struct {
		accept     string
		wantReads  int
		wantStatus int
	}{
		{"image", 1, http.StatusOK},
		{"files", 2, http.StatusNotModified},
		{"files,image", 2, http.StatusOK},
		{"image", 2, http.StatusOK},
	} {
		resp := clipboardRequest(t, srv, http.MethodGet, "?accept="+tc.accept, "", "", nil)
		if resp.Code != tc.wantStatus || resp.Header().Get("X-Clip-Seq") != "7" ||
			clip.reads != tc.wantReads || clip.hashes != 1 {
			t.Fatalf("accept=%s: %d %v, %d reads, %d hashes", tc.accept, resp.Code, resp.Header(), clip.reads, clip.hashes)
		}
		if tc.wantStatus == http.StatusOK {
			if resp.Header().Get("X-Clip-Hash") != imageHash || !bytes.Equal(resp.Body.Bytes(), pixels) {
				t.Fatalf("accept=%s: unexpected image response %v", tc.accept, resp.Header())
			}
		} else if resp.Body.Len() != 0 || resp.Header().Get("X-Clip-Hash") != "" {
			t.Fatalf("accept=%s: image leaked in %v %x", tc.accept, resp.Header(), resp.Body.Bytes())
		}
	}
}

func TestWindowsClipboardSequenceAfterWrite(t *testing.T) {
	const hwnd = 1
	pixels := makeSamplePNG(t, 1, 2, 3)
	payload := ClipPayload{Kind: ClipPNG, Data: pixels}
	for _, tc := range []struct {
		name    string
		owner   uintptr
		openWin uintptr
		advance uint32
		cached  bool
	}{
		{"close synthesizes two formats", hwnd, 0, 0, true},
		{"ownership taken after close", 2, 0, 0, false},
		{"another window opened clipboard", hwnd, 2, 0, false},
		{"sequence changes during sampling", hwnd, 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clip := &windowsClipboardSyncFixture{memClipboard: &memClipboard{seq: 3}}
			clip.cache.updateAfterWrite(payload, 3, nil, clip.SequenceNumber)
			clip.seq += 2 // CloseClipboard synthesizes CF_BITMAP and CF_DIBV5.
			seq, cacheSeq := clipboardSequenceAfterWrite(hwnd, clip.SequenceNumber, func() (uintptr, uintptr) {
				clip.seq += tc.advance
				return tc.owner, tc.openWin
			})
			clip.cache.updateAfterWrite(payload, cacheSeq, nil, clip.SequenceNumber)
			if seq != 5+tc.advance || clip.cache.valid != tc.cached {
				t.Fatalf("sequence %d, cache valid %t, want %d, %t", seq, clip.cache.valid, 5+tc.advance, tc.cached)
			}
			if !tc.cached {
				return
			}
			resp := clipboardRequest(t, newClipboardTestServer(clip), http.MethodGet, "?accept=image", "", "", nil)
			if resp.Code != http.StatusOK || resp.Header().Get("X-Clip-Seq") != "5" ||
				!bytes.Equal(resp.Body.Bytes(), pixels) || clip.reads != 0 || clip.hashes != 0 {
				t.Fatalf("GET after write: %d %v, %d snapshot reads, %d hashes", resp.Code, resp.Header(), clip.reads, clip.hashes)
			}
		})
	}
}

func TestWindowsClipboardRetriesTransientImageReads(t *testing.T) {
	const pngFormat = 0xc000
	const seq = 15
	pixels := makeSamplePNG(t, 1, 2, 3)
	dib, err := EncodePNGToDIB(pixels)
	if err != nil {
		t.Fatal(err)
	}
	dibPNG, err := DecodeDIBToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		failedFormat uintptr
		fallback     bool
	}{
		{"PNG temporarily unavailable", pngFormat, false},
		{"DIB temporarily unavailable", cfDIB, false},
		{"DIB fallback stays cached", pngFormat, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cache clipboardCache
			reads := 0
			readSnapshot := func(wantImage, _ bool) (clipboardSnapshot, uint32, error) {
				reads++
				var snap clipboardSnapshot
				err := snap.readImagesLocked(wantImage, pngFormat, func(format uintptr) bool {
					return tc.fallback || format == tc.failedFormat
				}, func(format uintptr, _ int) ([]byte, bool, error) {
					if reads == 1 && format == tc.failedFormat {
						return nil, true, nil
					}
					if format == cfDIB {
						return dib, false, nil
					}
					return pixels, false, nil
				})
				return snap, seq, err
			}
			sequence := func() uint32 { return seq }
			got, _, err := cache.read(true, false, sequence, readSnapshot)
			if err != nil || (cache.valid != tc.fallback) {
				t.Fatalf("first read: cache valid %t, error %v", cache.valid, err)
			}
			if tc.fallback {
				if got.Kind != ClipPNG || !bytes.Equal(got.Data, dibPNG) {
					t.Fatal("first read did not fall back to DIB")
				}
			} else if got.Kind != ClipEmpty {
				t.Fatalf("first read kind = %q, want empty", got.Kind)
			}
			want, wantReads := pixels, 2
			if tc.fallback {
				want, wantReads = dibPNG, 1
			} else if tc.failedFormat == cfDIB {
				want = dibPNG
			}
			got, _, err = cache.read(true, false, sequence, readSnapshot)
			if err != nil || reads != wantReads || got.Kind != ClipPNG || !bytes.Equal(got.Data, want) {
				t.Fatalf("second read: kind %q, %d snapshot reads, error %v", got.Kind, reads, err)
			}
		})
	}
}

func TestWindowsClipboardSnapshotSkipsDisabledImages(t *testing.T) {
	const pngFormat = 0xc000
	for _, format := range []uintptr{pngFormat, cfDIB} {
		for _, snap := range []clipboardSnapshot{{}, {text: []uint16{0}, kind: ClipText}} {
			err := snap.readImagesLocked(false, pngFormat, func(candidate uintptr) bool {
				return candidate == format
			}, func(uintptr, int) ([]byte, bool, error) {
				t.Fatalf("disabled image format %#x must not be copied for decoding", format)
				return nil, false, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := snap.payload(); got.Kind != ClipEmpty || len(got.Data) != 0 {
				t.Fatalf("disabled image format %#x: got %+v, want ClipEmpty", format, got)
			}
		}
	}
}

func testDropFilesBytes(paths []string, wide bool) []byte {
	raw := make([]byte, 20)
	binary.LittleEndian.PutUint32(raw, uint32(len(raw)))
	list := strings.Join(paths, "\x00") + "\x00\x00"
	if !wide {
		return append(raw, list...)
	}
	binary.LittleEndian.PutUint32(raw[16:], 1)
	for _, word := range utf16.Encode([]rune(list)) {
		raw = binary.LittleEndian.AppendUint16(raw, word)
	}
	return raw
}

func TestParseDropFilesBytes(t *testing.T) {
	wide := []string{`C:\one.txt`, `D:\资料\中文.txt`}
	ansi := []string{`C:\one.txt`, `D:\two.txt`}
	for _, tc := range []struct {
		raw  []byte
		want []string
	}{
		{testDropFilesBytes(wide, true), wide},
		{testDropFilesBytes(ansi, false), ansi},
	} {
		if got := parseDropFilesBytes(tc.raw); !slices.Equal(got, tc.want) {
			t.Errorf("decoded %q, want %q", got, tc.want)
		}
	}
	raw := testDropFilesBytes(wide, true)
	for _, offset := range []uint32{0, 19, uint32(len(raw)), ^uint32(0)} {
		bad := bytes.Clone(raw)
		binary.LittleEndian.PutUint32(bad, offset)
		if got := parseDropFilesBytes(bad); len(got) != 0 {
			t.Errorf("offset %d decoded %q", offset, got)
		}
	}
	for _, bad := range [][]byte{nil, raw[:19], raw[:len(raw)-1]} {
		if got := parseDropFilesBytes(bad); len(got) != 0 {
			t.Errorf("truncated DROPFILES (%d bytes) decoded %q", len(bad), got)
		}
	}
	many := make([]string, MaxClipboardFiles+1)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	for _, wide := range []bool{true, false} {
		limit := testDropFilesBytes(many[:MaxClipboardFiles], wide)
		if got := parseDropFilesBytes(limit); !slices.Equal(got, many[:MaxClipboardFiles]) {
			t.Errorf("wide=%t: complete selection at the limit returned %d files", wide, len(got))
		}
		for name, bad := range map[string][]byte{
			"file count":       testDropFilesBytes(many, wide),
			"missing list NUL": limit[:len(limit)-1],
			"byte limit":       append(limit, make([]byte, maxDropFilesBytes+1-len(limit))...),
		} {
			if got := parseDropFilesBytes(bad); got != nil {
				t.Errorf("wide=%t: %s returned %d files", wide, name, len(got))
			}
		}
	}
}

func TestParseDropFilesANSIUsesActiveCodePage(t *testing.T) {
	// Encode a representable non-ASCII filename with the system code page.
	encode := kernel32.NewProc("WideCharToMultiByte")
	const wcNoBestFitChars = 0x400
	flags := uintptr(wcNoBestFitChars)
	if cp := windows.GetACP(); cp == 65001 || cp == 54936 {
		flags = 0 // UTF-8 and GB18030 do not support WC_NO_BEST_FIT_CHARS.
	}
	for _, name := range []string{"é", "中", "А", "Ω", "א", "ش", "ก", "あ", "한"} {
		words := utf16.Encode([]rune(name))
		var encoded [8]byte
		n, _, err := encode.Call(0, flags, uintptr(unsafe.Pointer(&words[0])), uintptr(len(words)),
			uintptr(unsafe.Pointer(&encoded[0])), uintptr(len(encoded)), 0, 0)
		if n == 0 {
			t.Fatalf("WideCharToMultiByte: %v", err)
		}
		if string(encoded[:n]) == "?" {
			continue
		}
		raw := testDropFilesBytes([]string{`C:\` + string(encoded[:n]) + ".txt"}, false)
		want := []string{`C:\` + name + ".txt"}
		if got := parseDropFilesBytes(raw); !slices.Equal(got, want) {
			t.Errorf("code page %d: decoded %q, want %q", windows.GetACP(), got, want)
		}
		return
	}
	t.Fatalf("no representable test filename on code page %d", windows.GetACP())
}

func TestWindowsClipboardSnapshotFiles(t *testing.T) {
	const pngFormat = 0xc000
	paths := []string{`C:\example.txt`}
	raw := testDropFilesBytes(paths, true)
	png := makeSamplePNG(t, 1, 2, 3)
	for _, tc := range []struct {
		name                 string
		wantFiles, wantImage bool
		hasText              bool
		raw                  []byte
		want, companion      ClipKind
	}{
		{"files and text before PNG", true, true, true, raw, ClipFiles, ClipText},
		{"files with PNG", true, true, false, raw, ClipFiles, ClipPNG},
		{"files without disabled PNG", true, false, false, raw, ClipFiles, ClipEmpty},
		{"files disabled", false, true, true, raw, ClipText, ClipEmpty},
		{"empty files", true, true, true, nil, ClipText, ClipEmpty},
		{"corrupt files", true, true, false, []byte{1, 2, 3}, ClipPNG, ClipEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := clipboardSnapshotReader{
				withClipboard: func(read func() error) error { return read() },
				sequence:      func() uint32 { return 23 },
				available: func(format uintptr) bool {
					return format == cfHDrop || format == pngFormat || format == cfDIB || (format == cfUnicodeText && tc.hasText)
				},
				readBytes: func(format uintptr, limit int) ([]byte, bool, error) {
					switch {
					case tc.wantFiles && format == cfHDrop && limit == maxDropFilesBytes:
						return tc.raw, false, nil
					case !tc.hasText && tc.wantImage && format == pngFormat && limit == MaxClipboardBytes:
						return png, false, nil
					}
					t.Fatalf("unexpected read format %d or limit %d", format, limit)
					return nil, false, nil
				},
				readText: func() ([]uint16, error) {
					if !tc.hasText {
						t.Fatal("clipboard does not contain text")
					}
					return []uint16{'x', 0}, nil
				},
			}
			var cache clipboardCache
			got, seq, err := cache.read(tc.wantImage, tc.wantFiles, reader.sequence, func(wantImage, wantFiles bool) (clipboardSnapshot, uint32, error) {
				return reader.read(wantImage, wantFiles, pngFormat)
			})
			if err != nil {
				t.Fatal(err)
			}
			if seq != 23 {
				t.Fatalf("sequence = %d, want 23", seq)
			}
			if got.Kind != tc.want || (got.Kind == ClipFiles && !slices.Equal(got.Files, paths)) {
				t.Fatalf("unexpected payload %+v", got)
			}
			content := got
			if got.Kind == ClipFiles {
				if tc.companion == ClipEmpty {
					if got.companion != nil {
						t.Fatalf("unexpected companion %+v", got.companion)
					}
					return
				}
				if got.companion == nil || got.companion.Kind != tc.companion {
					t.Fatalf("companion %+v, want %s", got.companion, tc.companion)
				}
				content = *got.companion
			}
			if (content.Kind == ClipText && string(content.Data) != "x") ||
				(content.Kind == ClipPNG && !bytes.Equal(content.Data, png)) {
				t.Fatalf("unexpected %s data %x", content.Kind, content.Data)
			}
		})
	}
}
