package installer

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
)

func TestPBZXReaderMultiChunkConcurrentOrder(t *testing.T) {
	var stream bytes.Buffer
	stream.WriteString("pbzx")
	var flags [8]byte
	stream.Write(flags[:])

	var want bytes.Buffer
	for i := range 8 {
		chunk := bytes.Repeat([]byte{byte('A' + i)}, 4096+i*137)
		want.Write(chunk)

		var payload []byte
		if i%3 == 0 {
			// Uncompressed chunk (compLen == uncompLen)
			payload = chunk
		} else {
			var comp bytes.Buffer
			w, err := xz.NewWriter(&comp)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(chunk); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			payload = comp.Bytes()
		}
		var hdr [16]byte
		binary.BigEndian.PutUint64(hdr[0:8], uint64(len(chunk)))
		binary.BigEndian.PutUint64(hdr[8:16], uint64(len(payload)))
		stream.Write(hdr[:])
		stream.Write(payload)
	}

	pr := newPBZXReader(bytes.NewReader(stream.Bytes()))
	defer pr.Close()
	got, err := io.ReadAll(pr)
	if err != nil {
		t.Fatalf("ReadAll(pbzx): %v", err)
	}
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("pbzx output mismatch: got %d bytes, want %d bytes", len(got), want.Len())
	}
}

func TestPBZXReaderRejectsInvalidChunkLengths(t *testing.T) {
	var compressed bytes.Buffer
	w, err := xz.NewWriter(&compressed)
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("XZ"), 2048)
	if _, err := w.Write(chunk); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name            string
		stored, decoded uint64
		data            []byte
		want            string
	}{
		{"oversized stored length", maxPBZXChunkBytes + 1, 10, nil, "invalid pbzx chunk lengths"},
		{"oversized decoded length", 10, maxPBZXChunkBytes + 1, nil, "invalid pbzx chunk lengths"},
		{"truncated stored data", 5, 5, []byte("abcd"), "unexpected EOF"},
		{"short decoded output", uint64(compressed.Len()), uint64(len(chunk) + 1), compressed.Bytes(), "unexpected EOF"},
		{"long decoded output", uint64(compressed.Len()), uint64(len(chunk) - 1), compressed.Bytes(), "exceeds declared decoded length"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stream bytes.Buffer
			stream.WriteString("pbzx")
			var header [24]byte
			binary.BigEndian.PutUint64(header[8:16], tc.decoded)
			binary.BigEndian.PutUint64(header[16:24], tc.stored)
			stream.Write(header[:])
			stream.Write(tc.data)

			r := newPBZXReader(&stream)
			defer r.Close()
			if _, err := io.ReadAll(r); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("read pbzx = %v, want %q", err, tc.want)
			}
		})
	}
}
