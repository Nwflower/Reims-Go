package agent

import (
	"sync"

	"github.com/Nwflower/reims-go/internal/plugin"
)

type recipient struct {
	mgr *plugin.Manager
	id  string
}

var notices = struct {
	sync.Mutex
	pending map[recipient]chan func()
}{pending: make(map[recipient]chan func())}

// Notify serializes best-effort session events per plugin. A stalled sidecar
// cannot hold a console request or another plugin's queue. Recheck the host
// generation at delivery, independently of the original request's deadline.
func Notify(mgr *plugin.Manager, id, method string, params map[string]any, current func() bool) {
	key := recipient{mgr, id}
	notices.Lock()
	defer notices.Unlock()
	q := notices.pending[key]
	if q == nil {
		q = make(chan func(), 32)
		notices.pending[key] = q
		go key.drain(q)
	}
	select {
	case q <- func() {
		if current() {
			mgr.NotifySidecar(id, method, params)
		}
	}:
	default: // Never accumulate unbounded work behind a blocked endpoint.
	}
}

func (key recipient) drain(q chan func()) {
	for {
		notices.Lock()
		if len(q) == 0 {
			delete(notices.pending, key)
			notices.Unlock()
			return
		}
		send := <-q
		notices.Unlock()
		send()
	}
}
