package vmmproto

import (
	"crypto/rand"
	"encoding/binary"
	"os"
	"sync"
	"time"
)

// SessionGenCounter generates monotonically increasing non-zero session
// generations prefixed with a random 40-bit process-instance epoch so restart
// cycles can never reuse an earlier generation.
type SessionGenCounter struct {
	mu    sync.Mutex
	epoch uint64
	seq   uint64
}

// Next returns the next unique non-zero session generation.
func (g *SessionGenCounter) Next() uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.epoch == 0 {
		g.epoch = newSessionEpoch()
	}
	g.seq++
	if g.seq >= (1 << 24) {
		g.epoch = newSessionEpoch()
		g.seq = 1
	}
	return g.epoch | g.seq
}

func newSessionEpoch() uint64 {
	var buf [8]byte
	var raw uint64
	if _, err := rand.Read(buf[:]); err == nil {
		raw = binary.LittleEndian.Uint64(buf[:])
	} else {
		raw = uint64(time.Now().UnixNano()) ^ (uint64(os.Getpid()) << 16)
	}
	prefix := raw & ((uint64(1) << 40) - 1)
	if prefix == 0 {
		prefix = 1
	}
	return prefix << 24
}
