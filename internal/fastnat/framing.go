package fastnat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	minEthernetFrameSize = 14
	maxEthernetFrameSize = 65535
)

// ErrFrameTooLarge indicates a QEMU stream frame exceeds maxEthernetFrameSize.
var ErrFrameTooLarge = errors.New("fastnat: ethernet frame exceeds maximum size")

// readFrame reads one 4-byte big-endian length-prefixed Ethernet frame from a
// QEMU `-netdev stream` connection into buf (reusing capacity when possible).
func readFrame(r io.Reader, buf []byte) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > maxEthernetFrameSize {
		return nil, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, n)
	}
	if cap(buf) < int(n) {
		buf = make([]byte, n)
	} else {
		buf = buf[:n]
	}
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// writeFrame writes one 4-byte big-endian length-prefixed Ethernet frame to a
// QEMU `-netdev stream` connection using a single combined write when possible.
func writeFrame(w io.Writer, frame []byte, scratch []byte) ([]byte, error) {
	if len(frame) < minEthernetFrameSize || len(frame) > maxEthernetFrameSize {
		return scratch, fmt.Errorf("%w: %d bytes", ErrFrameTooLarge, len(frame))
	}
	total := 4 + len(frame)
	if cap(scratch) < total {
		scratch = make([]byte, total)
	} else {
		scratch = scratch[:total]
	}
	binary.BigEndian.PutUint32(scratch[:4], uint32(len(frame)))
	copy(scratch[4:], frame)
	if _, err := w.Write(scratch); err != nil {
		return scratch, err
	}
	return scratch, nil
}
