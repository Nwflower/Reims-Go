package fastnat

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	want := make([]byte, 64)
	for i := range want {
		want[i] = byte(i)
	}
	var wire bytes.Buffer
	scratch, err := writeFrame(&wire, want, nil)
	if err != nil {
		t.Fatalf("writeFrame: %v", err)
	}
	if len(scratch) != 4+len(want) {
		t.Fatalf("scratch len = %d, want %d", len(scratch), 4+len(want))
	}
	got, err := readFrame(&wire, nil)
	if err != nil {
		t.Fatalf("readFrame: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("round-trip mismatch: got %x, want %x", got, want)
	}
}

func TestFrameRejectsInvalidSizes(t *testing.T) {
	var wire bytes.Buffer
	if _, err := writeFrame(&wire, make([]byte, minEthernetFrameSize-1), nil); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("expected ErrFrameTooLarge for short frame, got %v", err)
	}
	if _, err := writeFrame(&wire, make([]byte, maxEthernetFrameSize+1), nil); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("expected ErrFrameTooLarge for oversized frame, got %v", err)
	}

	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], maxEthernetFrameSize+1)
	if _, err := readFrame(bytes.NewReader(hdr[:]), nil); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("expected ErrFrameTooLarge on read, got %v", err)
	}
}

func TestQEMUArgs(t *testing.T) {
	args, err := QEMUArgs("reims_fastnat_net0", "reims_fastnat_dev0", "52:54:00:AA:BB:CC", `C:\tmp\a,b\fastnat.sock`)
	if err != nil {
		t.Fatalf("QEMUArgs: %v", err)
	}
	if len(args) != 4 || args[0] != "-netdev" || args[2] != "-device" {
		t.Fatalf("unexpected args structure: %v", args)
	}
	if !strings.Contains(args[1], `addr.path=C:\tmp\a,,b\fastnat.sock`) {
		t.Fatalf("expected escaped comma in netdev path, got %q", args[1])
	}
	if !strings.Contains(args[3], "mac=52:54:00:aa:bb:cc") {
		t.Fatalf("expected lowercased mac, got %q", args[3])
	}

	if _, err := QEMUArgs("id", "dev", "ff:ff:ff:ff:ff:ff", "/tmp/a.sock"); err == nil {
		t.Fatal("expected multicast MAC to be rejected")
	}
}
