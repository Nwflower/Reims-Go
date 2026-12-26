package pluginproto

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestFrameStream(t *testing.T) {
	var wire bytes.Buffer
	wire.WriteString("X-Extension: ignored\ncontent-length: 2\n\n{}")
	for _, p := range []string{"", "你好"} {
		if err := WriteFrame(&wire, []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	r := bufio.NewReaderSize(&wire, 16)
	for _, want := range []string{"{}", "", "你好"} {
		if got, err := ReadFrame(r); err != nil || string(got) != want {
			t.Fatalf("ReadFrame = %q, %v, want %q", got, err, want)
		}
	}
	if _, err := ReadFrame(r); err != io.EOF {
		t.Fatalf("end of stream = %v", err)
	}
}

func TestFrameLimits(t *testing.T) {
	for _, header := range []string{
		"Other: 0",
		"Content-Length: -1",
		"Content-Length: 8388609",
		"Content-Length: 0\ncontent-length: 1",
		strings.Repeat("x\n", maxHeaderLines) + "Content-Length: 0",
		strings.Repeat("x", maxHeaderBytes) + "\nContent-Length: 0",
		strings.Repeat(strings.Repeat("x", 2048)+"\n", 4) + "Content-Length: 0",
	} {
		r := bufio.NewReaderSize(strings.NewReader(header+"\n\n"), 16)
		if _, err := ReadFrame(r); err == nil || err == io.ErrUnexpectedEOF {
			t.Errorf("invalid header accepted (%d bytes): %v", len(header), err)
		}
	}
	for _, wire := range []string{"Content-Len", "Content-Length: 1\n", "Content-Length: 1\n\n"} {
		if _, err := ReadFrame(bufio.NewReader(strings.NewReader(wire))); err != io.ErrUnexpectedEOF {
			t.Errorf("truncated frame %q: %v", wire, err)
		}
	}
	var w bytes.Buffer
	if err := WriteFrame(&w, make([]byte, MaxRPCFrameBytes+1)); err == nil || w.Len() != 0 {
		t.Fatal("oversized frame must fail before writing the header")
	}
}
