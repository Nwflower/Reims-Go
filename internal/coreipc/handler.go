package coreipc

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
)

const maxReentrantWorkers = 16

type handlerKey struct{ conn *Conn }

type request struct {
	ctx    context.Context
	cancel context.CancelFunc
	id     uint64
	method string
	params json.RawMessage
	size   int
}

// schedule runs under mu. A callback may be needed by every ordinary worker
// (or every other callback), so it must start immediately or fail immediately.
func (c *Conn) schedule(f frame) bool {
	method, params, ok := split(f.body)
	if !ok || c.running[f.id] != nil {
		return false
	}
	if c.handle == nil {
		return c.enqueue(failure(f.id, missingBody))
	}
	depth := f.flags >> depthShift
	if len(c.running) >= maxRequests || c.requestBytes+len(f.body) > maxQueuedBytes ||
		depth != 0 && c.reentrantWorkers >= maxReentrantWorkers {
		return c.enqueue(failure(f.id, busyBody))
	}
	ctx, cancel := context.WithCancel(c.handlerContexts[depth])
	r := request{ctx, cancel, f.id, method, params, len(f.body)}
	c.running[f.id] = cancel
	c.requestBytes += r.size
	if depth != 0 {
		c.reentrantWorkers++
	} else if c.workers >= maxConcurrentHandlers {
		c.backlog = append(c.backlog, r)
		return true
	} else {
		c.workers++
	}
	c.wg.Add(1)
	go c.worker(r, depth != 0)
	return true
}

// cancelRequest runs under mu, so dequeue and cancellation cannot both own
// the same request's budget. Active handlers retain theirs until they return.
func (c *Conn) cancelRequest(id uint64) {
	cancel := c.running[id]
	if cancel == nil {
		return
	}
	cancel()
	for i, r := range c.backlog {
		if r.id == id {
			c.backlog = slices.Delete(c.backlog, i, i+1)
			delete(c.running, id)
			c.requestBytes -= r.size
			return
		}
	}
}

func (c *Conn) worker(r request, reentrant bool) {
	defer c.wg.Done()
	for {
		reply := c.invoke(r)
		c.mu.Lock()
		ok := r.ctx.Err() != nil || c.enqueue(reply)
		delete(c.running, r.id)
		c.requestBytes -= r.size
		r.cancel()
		if reentrant || !ok || len(c.backlog) == 0 || c.ctx.Err() != nil {
			if reentrant {
				c.reentrantWorkers--
			} else {
				c.workers--
			}
			c.mu.Unlock()
			if !ok {
				c.Close()
			}
			return
		}
		r = shift(&c.backlog)
		c.mu.Unlock()
	}
}

func (c *Conn) invoke(r request) (reply frame) {
	defer func() {
		if recover() != nil {
			reply = failure(r.id, encodeError(errors.New("coreipc: handler panic")))
		}
	}()
	if r.ctx.Err() != nil {
		return frame{}
	}
	result, err := c.handle(r.ctx, c, r.method, r.params)
	if err != nil {
		return failure(r.id, encodeError(err))
	}
	if r.ctx.Err() != nil {
		return frame{}
	}
	data, err := json.Marshal(result)
	if err != nil {
		return failure(r.id, encodeError(errors.New("coreipc: cannot encode reply")))
	}
	if len(data) > MaxFrameBytes {
		return failure(r.id, encodeError(ErrTooLarge))
	}
	return frame{kind: Resp, id: r.id, body: data}
}
