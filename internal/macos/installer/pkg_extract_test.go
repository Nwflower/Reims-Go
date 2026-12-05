package installer

import (
	"bytes"
	"encoding/binary"
	"io"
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
