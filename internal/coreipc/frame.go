package coreipc

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	MaxFrameBytes            = 16 << 20 // limit applies to complete, reassembled messages too
	fragmentBytes            = 64 << 10
	magic                    = 0x52495043 // RIPC
	headerBytes              = 20
	more              uint16 = 1
	continuation      uint16 = 2
	failed            uint16 = 4
	FlagReentrant     uint16 = 8
	depthShift               = 4
	maxReentrantDepth        = 4
)

type Kind uint8

const (
	Req Kind = iota + 1
	Resp
	Event
	Cancel
	Ping
	Pong
)

// FrameHeader is big endian on the wire. IDs are scoped to the requester,
// so simultaneous calls in opposite directions may use the same ID.
type FrameHeader struct {
	Magic      uint32
	Version    uint8
	Kind       Kind
	Flags      uint16
	StreamID   uint64
	PayloadLen uint32
}

var (
	ErrProtocol = errors.New("coreipc: malformed frame")
	ErrTooLarge = errors.New("coreipc: payload exceeds limit")
)

type frame struct {
	kind  Kind
	id    uint64
	flags uint16
	body  []byte
}

func (h FrameHeader) encode(b []byte) {
	binary.BigEndian.PutUint32(b, h.Magic)
	b[4], b[5] = h.Version, byte(h.Kind)
	binary.BigEndian.PutUint16(b[6:], h.Flags)
	binary.BigEndian.PutUint64(b[8:], h.StreamID)
	binary.BigEndian.PutUint32(b[16:], h.PayloadLen)
}

func (h FrameHeader) valid() bool {
	if h.Magic != magic || h.Version != Version || h.PayloadLen > MaxFrameBytes ||
		h.PayloadLen > fragmentBytes || (h.StreamID == 0) != (h.Kind == Event) {
		return false
	}
	switch h.Kind {
	case Req, Resp:
		if h.PayloadLen == 0 || h.Flags&more != 0 && h.PayloadLen != fragmentBytes {
			return false
		}
		if h.Kind == Resp {
			return h.Flags & ^(more|continuation) == 0 || h.Flags == failed && h.PayloadLen <= smallResponse
		}
		depth := h.Flags >> depthShift
		return h.Flags&failed == 0 && depth <= maxReentrantDepth &&
			(h.Flags&FlagReentrant != 0) == (depth != 0)
	case Event:
		return h.Flags == 0 && h.PayloadLen > 0
	case Cancel, Ping, Pong:
		return h.Flags == 0 && h.PayloadLen == 0
	}
	return false
}

func readFrame(r io.Reader) (frame, error) {
	var b [headerBytes]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return frame{}, err
	}
	h := FrameHeader{
		Magic:      binary.BigEndian.Uint32(b[:]),
		Version:    b[4],
		Kind:       Kind(b[5]),
		Flags:      binary.BigEndian.Uint16(b[6:]),
		StreamID:   binary.BigEndian.Uint64(b[8:]),
		PayloadLen: binary.BigEndian.Uint32(b[16:]),
	}
	if !h.valid() {
		return frame{}, ErrProtocol
	}
	f := frame{h.Kind, h.StreamID, h.Flags, make([]byte, h.PayloadLen)}
	_, err := io.ReadFull(r, f.body)
	return f, err
}

// Exactly one bulk transfer can be unfinished per direction. A Cancel can
// abandon its partial request, and independent controls can pass between
// fragments. This bounds reassembly memory even for a hostile peer.
func (partial *frame) assemble(f frame) (frame, error) {
	if f.flags&continuation != 0 {
		if partial.kind != f.kind || partial.id != f.id || len(partial.body)+len(f.body) > MaxFrameBytes ||
			partial.flags&^more != f.flags&^(more|continuation) {
			return frame{}, ErrProtocol
		}
		partial.body = append(partial.body, f.body...)
		if f.flags&more != 0 {
			return frame{}, nil
		}
		f.body = partial.body
		f.flags &^= continuation
		*partial = frame{}
	} else if f.flags&more != 0 {
		if partial.kind != 0 {
			return frame{}, ErrProtocol
		}
		*partial = f
		return frame{}, nil
	} else if partial.id == f.id && partial.kind != 0 {
		if f.kind == partial.kind {
			return frame{}, ErrProtocol
		}
		if f.kind == Cancel && partial.kind == Req {
			*partial = frame{}
		}
	}
	return f, nil
}

// The only writer emits header and payload in one OS write. Control traffic
// gets another scheduling opportunity after at most one 64 KiB fragment.
func (c *Conn) writeLoop() {
	defer c.wg.Done()
	defer c.Close()
	var bulk frame
	buf := make([]byte, headerBytes+fragmentBytes)
	for {
		f, ok := c.nextFrame(&bulk)
		if !ok {
			select {
			case <-c.Closed():
				return
			case <-c.wake:
				continue
			}
		}
		h := FrameHeader{magic, Version, f.kind, f.flags, f.id, uint32(len(f.body))}
		h.encode(buf)
		n := headerBytes + copy(buf[headerBytes:], f.body)
		if written, err := c.raw.Write(buf[:n]); err != nil || written != n {
			return
		}
	}
}

func (c *Conn) readLoop() {
	defer c.wg.Done()
	defer c.Close()
	var partial frame
	for {
		f, err := readFrame(c.raw)
		if err != nil {
			return
		}
		f, err = partial.assemble(f)
		if err != nil || f.kind != 0 && !c.dispatch(f) {
			return
		}
	}
}
