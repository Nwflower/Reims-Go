package packetbridge

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
	"testing"
)

func guestStream(frames ...[]byte) []byte {
	var buf []byte
	for _, frame := range frames {
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(frame)))
		buf = append(buf, frame...)
	}
	return buf
}

func outboundFrame(b *Bridge, tag byte) []byte {
	f := testHostIPFrame(4, 17, 64)
	copy(f[:6], []byte{2, 0, 0, 0, 0, 1})
	copy(f[6:12], b.translator.guest)
	f[29], f[33] = 20, 40
	f[len(f)-1] = tag
	return f
}

func TestGuestBatchFraming(t *testing.T) {
	_, b := testHostHub(t, false)
	var frames [][]byte
	for i := range 2*maxGuestBatch + 1 {
		frames = append(frames, outboundFrame(b, byte(i)))
	}
	var sizes []int
	stream := guestStream(frames...)
	var queued, single int
	c := &capture{handle: 1, procs: &pcapProcs{
		sendQueue: func(_ uintptr, data []byte) uint32 {
			queued++
			return uint32(len(data))
		},
		sendPacket: func(_ uintptr, _ []byte) int32 {
			single++
			return 0
		},
	}}
	b.readGuest(bytes.NewReader(stream), func(batch [][]byte) int {
		sizes = append(sizes, len(batch))
		for _, frame := range batch {
			if len(frames) == 0 || !bytes.Equal(frame, frames[0]) {
				t.Fatal("frame order or contents changed")
			}
			frames = frames[1:]
		}
		return c.writePackets(batch)
	})
	if !slices.Equal(sizes, []int{32, 32, 1}) || len(frames) != 0 || queued != 2 || single != 1 {
		t.Fatalf("batch sizes %v, remaining %d, queued=%d single=%d", sizes, len(frames), queued, single)
	}
}

func TestGuestBatchFlushesBeforePartialOrInvalidFrame(t *testing.T) {
	_, b := testHostHub(t, false)
	first := outboundFrame(b, 1)
	second := make([]byte, maxGuestFrame)
	copy(second, outboundFrame(b, 2))
	data := guestStream(first, second)
	for _, split := range []int{1, 4, len(first) + 5, len(first) + 8, len(data) - 1} {
		r := io.MultiReader(bytes.NewReader(data[:split]), bytes.NewReader(data[split:]))
		var got []int
		b.readGuest(r, func(batch [][]byte) int {
			for _, frame := range batch {
				got = append(got, len(frame))
			}
			return len(batch)
		})
		if !slices.Equal(got, []int{len(first), maxGuestFrame}) {
			t.Fatalf("split at %d: %v", split, got)
		}
	}
	for _, n := range []uint32{0, 13, maxGuestFrame + 1, 0xffffffff} {
		buf := binary.BigEndian.AppendUint32(guestStream(first), n)
		buf = append(buf, guestStream(first)...)
		calls := 0
		b.readGuest(bytes.NewReader(buf), func(batch [][]byte) int {
			calls++
			if len(batch) != 1 || !bytes.Equal(batch[0], first) {
				t.Fatal("invalid length changed the preceding frame")
			}
			return 1
		})
		if calls != 1 {
			t.Fatalf("length %d: got %d calls", n, calls)
		}
	}
}

func TestGuestBatchPreservesRouting(t *testing.T) {
	for _, wireless := range []bool{false, true} {
		h, b := testHostHub(t, wireless)
		bad, local := outboundFrame(b, 2), outboundFrame(b, 3)
		bad[6] ^= 1
		copy(local[:6], h.hostMAC)
		local[33] = 10
		stream := guestStream(outboundFrame(b, 1), bad, local, outboundFrame(b, 4))
		b.readGuest(bytes.NewReader(stream), func(batch [][]byte) int {
			if len(batch) != 2 || batch[0][len(batch[0])-1] != 1 || batch[1][len(batch[1])-1] != 4 {
				t.Fatal("local or invalid frame reached the physical link")
			}
			want := b.translator.guest
			if wireless {
				want = h.hostMAC
			}
			for _, frame := range batch {
				if !bytes.Equal(frame[6:12], want) {
					t.Fatal("incorrect wired or wireless source MAC")
				}
			}
			return len(batch)
		})
		if sent, _ := b.Stats(); sent != 2 || len(h.hostSend) != 1 || !bytes.Equal((<-h.hostSend).frame, local) {
			t.Fatalf("wireless=%v: sent=%d, incorrect host delivery", wireless, sent)
		}
	}
}

func TestNpcapSendQueueAndShortWrite(t *testing.T) {
	_, b := testHostHub(t, false)
	first, second := outboundFrame(b, 1), outboundFrame(b, 2)
	calls, single := 0, 0
	p := &pcapProcs{sendPacket: func(handle uintptr, _ []byte) int32 {
		if handle != 1 {
			t.Fatal("wrong physical handle")
		}
		single++
		return 0
	}}
	c := &capture{handle: 1, hostHandle: 2, procs: p}
	stream := guestStream(first, second)
	b.readGuest(bytes.NewReader(stream), c.writePackets)
	if single != 2 {
		t.Fatal("missing queue API did not use individual sends")
	}
	p.sendQueue = func(handle uintptr, data []byte) uint32 {
		calls++
		if handle != 1 {
			t.Fatal("wrong queue handle")
		}
		size := len(data)
		for _, frame := range [][]byte{first, second} {
			if len(data) < 16+len(frame) || binary.LittleEndian.Uint64(data) != 0 ||
				binary.LittleEndian.Uint32(data[8:]) != uint32(len(frame)) ||
				binary.LittleEndian.Uint32(data[12:]) != uint32(len(frame)) ||
				!bytes.Equal(data[16:16+len(frame)], frame) {
				t.Fatal("bad Windows pcap_pkthdr or payload")
			}
			data = data[16+len(frame):]
		}
		if len(data) != 0 {
			t.Fatal("unexpected queue padding")
		}
		if calls == 1 {
			return uint32(size)
		}
		return uint32(size - 1)
	}
	b.readGuest(bytes.NewReader(stream), c.writePackets)
	b.readGuest(bytes.NewReader(stream), c.writePackets)
	if sent, _ := b.Stats(); calls != 2 || single != 2 || sent != 5 || b.Dropped() != 1 {
		t.Fatalf("short write or replay: calls=%d single=%d sent=%d dropped=%d", calls, single, sent, b.Dropped())
	}
	b.readGuest(bytes.NewReader(stream), c.writePackets)
	if calls != 2 || single != 4 {
		t.Fatal("next batch did not fall back after a short write")
	}
}
