package pluginproto

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
)

const CancelRequest = "$/cancelRequest"

const InvalidIDResponse = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"invalid request ID"}}`

// InvalidRequestID separates unsupported IDs from notifications (no ID)
// and from a duplicate request that is already in flight.
func InvalidRequestID(id json.RawMessage) bool {
	return len(id) != 0 && RequestKey(id) == ""
}

type CancelParams struct {
	ID json.RawMessage `json:"id"`
}

// Inflight belongs to one direction of one connection. Register synchronously
// in the frame reader so a fast cancellation cannot overtake the request.
type Inflight struct {
	mu    sync.Mutex
	calls map[string]context.CancelFunc
}

func (s *Inflight) Start(parent context.Context, id json.RawMessage) (context.Context, func(), bool) {
	if len(id) == 0 {
		return parent, func() {}, true
	}
	key := RequestKey(id)
	if key == "" {
		return nil, nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = make(map[string]context.CancelFunc)
	}
	if s.calls[key] != nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(parent)
	s.calls[key] = cancel
	return ctx, func() {
		cancel()
		s.mu.Lock()
		delete(s.calls, key)
		s.mu.Unlock()
	}, true
}

func (s *Inflight) Cancel(raw json.RawMessage) {
	var p CancelParams
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	s.mu.Lock()
	cancel := s.calls[RequestKey(p.ID)]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// RequestKey is shared by requests, responses and cancellation notifications.
// Normalize decimal coefficients without rounding IDs through float64 or
// allocating a string proportional to the exponent.
func RequestKey(id json.RawMessage) string {
	id = bytes.TrimSpace(id)
	if !json.Valid(id) {
		return ""
	}
	if id[0] == '"' {
		var v string
		if json.Unmarshal(id, &v) != nil {
			return ""
		}
		return "s:" + v
	}
	if id[0] != '-' && (id[0] < '0' || id[0] > '9') {
		return ""
	}
	raw, neg := strings.CutPrefix(string(id), "-")
	var exp int64
	if i := strings.IndexAny(raw, "Ee"); i >= 0 {
		n, err := strconv.ParseInt(raw[i+1:], 10, 32)
		if err != nil {
			return ""
		}
		exp = n
		raw = raw[:i]
	}
	whole, frac, _ := strings.Cut(raw, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return "n:0"
	}
	coeff := strings.TrimRight(digits, "0")
	exp += int64(len(digits) - len(coeff) - len(frac))
	if neg {
		coeff = "-" + coeff
	}
	return "n:" + coeff + "e" + strconv.FormatInt(exp, 10)
}
