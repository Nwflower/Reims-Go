package webcam

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"sync"
	"time"
)

const uvcHeaderLen = 12

// FrameSlicer splits MJPEG frames into UVC 1.00 payload packets with 12-byte
// headers containing FID, EOF, PTS, and SCR fields.
type FrameSlicer struct {
	maxPkt    int
	fid       uint8
	startTime time.Time

	curFrame []byte
	curOff   int
	curPTS   uint32
}

// NewFrameSlicer creates a slicer targeting maxPkt bytes per payload packet.
func NewFrameSlicer(maxPkt int) *FrameSlicer {
	if maxPkt <= uvcHeaderLen {
		maxPkt = int(bulkMaxXfr)
	}
	return &FrameSlicer{
		maxPkt:    maxPkt,
		startTime: time.Now(),
	}
}

// Reset discards any partially sent frame.
func (s *FrameSlicer) Reset() {
	s.curFrame = nil
	s.curOff = 0
}

// BeginFrameBytes loads a complete JPEG frame for slicing.
func (s *FrameSlicer) BeginFrameBytes(jpegData []byte) {
	s.curFrame = jpegData
	s.curOff = 0
	s.curPTS = uint32(s.clockTicks())
}

// NextPacketMax emits the next payload packet up to limit bytes and reports
// whether it finishes the current frame (EOF).
func (s *FrameSlicer) NextPacketMax(limit int) ([]byte, bool) {
	if limit > s.maxPkt || limit <= uvcHeaderLen {
		limit = s.maxPkt
	}
	if len(s.curFrame) == 0 {
		return nil, true
	}
	chunkMax := limit - uvcHeaderLen
	rem := len(s.curFrame) - s.curOff
	eof := rem <= chunkMax
	chunkLen := rem
	if !eof {
		chunkLen = chunkMax
	}

	pkt := make([]byte, uvcHeaderLen+chunkLen)
	pkt[0] = uvcHeaderLen
	info := byte(0x8C) | (s.fid & 1) // EOH (0x80) | SCR (0x08) | PTS (0x04) | FID
	if eof {
		info |= 0x02 // EOF
	}
	pkt[1] = info
	binary.LittleEndian.PutUint32(pkt[2:6], s.curPTS)
	ticks := s.clockTicks()
	binary.LittleEndian.PutUint32(pkt[6:10], uint32(ticks))
	binary.LittleEndian.PutUint16(pkt[10:12], uint16((ticks/30000)&0x07FF))

	copy(pkt[uvcHeaderLen:], s.curFrame[s.curOff:s.curOff+chunkLen])
	s.curOff += chunkLen
	if eof {
		s.fid ^= 1
		s.curFrame = nil
		s.curOff = 0
	}
	return pkt, eof
}

func (s *FrameSlicer) clockTicks() uint64 {
	// 30 MHz UVC clock matching VC header dwClockFrequency.
	return uint64(time.Since(s.startTime).Nanoseconds()) * 3 / 100
}

var (
	placeholderMu    sync.Mutex
	placeholderCache = make(map[uint32][]byte)
)

// darkPlaceholderJPEG returns a cached dark MJPEG frame for cold-open fallback
// so macOS never times out waiting for the very first Bulk IN response.
func darkPlaceholderJPEG(w, h int) []byte {
	key := (uint32(w) << 16) | uint32(h)
	placeholderMu.Lock()
	defer placeholderMu.Unlock()
	if cached, ok := placeholderCache[key]; ok {
		return cached
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bg := color.RGBA{16, 18, 24, 255}
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, bg)
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 60})
	out := buf.Bytes()
	placeholderCache[key] = out
	return out
}
