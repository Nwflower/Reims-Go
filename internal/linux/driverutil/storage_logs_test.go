package driverutil

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

type logReadProbe struct {
	*os.File
	offset int64
	bytes  int
}

func (p *logReadProbe) ReadAt(b []byte, off int64) (int, error) {
	p.bytes += len(b)
	p.offset = off
	return p.File.ReadAt(b, off)
}

func TestReadLogsBoundedTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vm.log")
	find := func(string) (int, string, error) { return 0, dir, nil }
	for _, want := range []string{"", "日志\r\nwithout final LF", "raw\xff\x00"} {
		if want != "" {
			if err := os.WriteFile(path, []byte(want), 0600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := ReadLogs(t.Context(), "vm", "vm.log", find)
		if err != nil || got != want {
			t.Fatalf("small/missing = %q, %v", got, err)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const size = 20 << 20
	const offset = size - maxLogBytes
	// The raw window starts in the middle of a UTF-8 rune.
	data := []byte("头" + strings.Repeat("旧", 32) + "\r\n首行\n")
	if _, err = f.WriteAt(data, offset-1); err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt(bytes.Repeat([]byte("x"), size-offset-len(data)+1), offset+int64(len(data))-1); err != nil {
		t.Fatal(err)
	}
	const end = "\r\n最后一行"
	if _, err = f.WriteAt([]byte(end), size-int64(len(end))); err != nil {
		t.Fatal(err)
	}
	probe := &logReadProbe{File: f}
	got, err := readLogTail(probe, size)
	if err != nil || probe.offset != offset || probe.bytes != maxLogBytes {
		t.Fatalf("read at %d requested %d: %v", probe.offset, probe.bytes, err)
	}
	if len(got) > maxLogBytes || !strings.HasPrefix(got, logTruncated+"首行\n") || !strings.HasSuffix(got, end) || !utf8.ValidString(got) {
		t.Fatalf("invalid tail, length %d", len(got))
	}
	if actual, err := ReadLogs(t.Context(), "vm", "vm.log", find); err != nil || actual != got {
		t.Fatalf("ReadLogs mismatched: %v", err)
	}
}

func TestLogTailJSONAndLongLines(t *testing.T) {
	for _, pattern := range []string{"界", "\x00<&\u2028", "\xff"} {
		data := bytes.Repeat([]byte(pattern), maxLogBytes/len(pattern)+1)
		got, err := readLogTail(bytes.NewReader(data), int64(len(data)))
		if err != nil || len(got) > maxLogBytes || !strings.HasPrefix(got, logTruncated) || !strings.HasSuffix(got, pattern) || (utf8.ValidString(pattern) && !utf8.ValidString(got)) {
			t.Fatalf("pattern %q: %d bytes, %v", pattern, len(got), err)
		}
		encoded, err := json.Marshal(got)
		if err != nil || len(encoded) > maxEncodedLogBytes {
			t.Fatalf("JSON size=%d err=%v", len(encoded), err)
		}
	}
}

func TestLogTailFitsSidecarFrame(t *testing.T) {
	const size = 20 << 20
	content, err := readLogTail(bytes.NewReader(make([]byte, size)), size)
	if err != nil || !strings.HasPrefix(content, logTruncated) || !strings.HasSuffix(content, "\x00") {
		t.Fatalf("tail size=%d err=%v", len(content), err)
	}
	frame, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": strings.Repeat("x", 32<<10),
		"result": map[string]string{"content": content},
	})
	if err != nil || len(frame) > pluginproto.MaxRPCFrameBytes {
		t.Fatalf("frame size=%d err=%v", len(frame), err)
	}
	if err := pluginproto.WriteFrame(io.Discard, frame); err != nil {
		t.Fatal(err)
	}
	t.Logf("JSON-RPC frame: %d bytes", len(frame))
}

func BenchmarkReadLogTail20MiB(b *testing.B) {
	data := bytes.Repeat([]byte("example\n"), (20<<20)/8)
	reader := bytes.NewReader(data)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := readLogTail(reader, int64(len(data))); err != nil {
			b.Fatal(err)
		}
	}
}
