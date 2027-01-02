package packetbridge

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"net"
	"strings"
	"testing"

	"github.com/Microsoft/go-winio"
)

func TestSwitchNpcapBatch(t *testing.T) {
	_, b := testHostHub(t, false)
	b.cfg.FyRunPath = "fyrun.exe"
	// Consecutive records include the maximum size, a forged source, and
	// a final truncated body which must never enter the capture queue.
	first := outboundFrame(b, 1)
	bad := outboundFrame(b, 2)
	bad[6] ^= 1
	last := make([]byte, 2048)
	copy(last, outboundFrame(b, 3))
	var stream []byte
	for _, frame := range [][]byte{first, bad, last, first} {
		stream = binary.BigEndian.AppendUint16(stream, uint16(len(frame)))
		stream = append(stream, frame...)
	}
	var sent [][]byte
	cap := &capture{handle: 1, procs: &pcapProcs{
		sendPacket: func(_ uintptr, packet []byte) int32 {
			sent = append(sent, bytes.Clone(packet))
			return 0
		},
	}}
	b.readGuest(bytes.NewReader(stream[:len(stream)-1]), cap.writePackets)
	if len(sent) != 2 || !bytes.Equal(sent[0], first) || !bytes.Equal(sent[1], last) {
		t.Fatalf("unexpected Npcap output (%d frames)", len(sent))
	}
}

func testSwitchEndpoint(string) string { return "reims-test-" + rand.Text() }

func dialTestSwitch(ctx context.Context, name string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, "\\\\.\\pipe\\"+name)
}

func TestSwitchLocalPipeNames(t *testing.T) {
	for _, name := range []string{"", " ", ".", "..", "a/b", "a\\b", "a\x00b", "remote:1", "x:nat",
		"\\\\server\\pipe\\remote", strings.Repeat("x", 248), strings.Repeat("🌏", 124)} {
		if _, err := switchAddress(name); err == nil {
			t.Errorf("accepted invalid switch name %q", name)
		}
	}
	for _, name := range []string{"test", "\\\\.\\pipe\\test"} {
		if addr, err := switchAddress(name); err != nil || addr != "\\\\.\\pipe\\test" {
			t.Fatalf("switchAddress(%q) = %q, %v", name, addr, err)
		}
	}
}
