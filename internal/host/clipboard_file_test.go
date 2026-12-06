//go:build windows

package host

import (
	"bytes"
	"testing"
)

func TestDropFilesPayload(t *testing.T) {
	got := buildDropFilesPayload([]string{`C:\a.zip`, `D:\😀.zip`})
	want := []byte{
		20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0,
		'C', 0, ':', 0, '\\', 0, 'a', 0, '.', 0, 'z', 0, 'i', 0, 'p', 0, 0, 0,
		'D', 0, ':', 0, '\\', 0, 0x3d, 0xd8, 0x00, 0xde, '.', 0, 'z', 0, 'i', 0, 'p', 0, 0, 0,
		0, 0,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("DROPFILES payload = % x, want % x", got, want)
	}
	if empty := buildDropFilesPayload(nil); !bytes.Equal(empty[:20], want[:20]) || !bytes.Equal(empty[20:], []byte{0, 0, 0, 0}) {
		t.Fatalf("empty DROPFILES payload = % x", empty)
	}
}
