package coreipc

const maxEvents = 64

type event struct {
	name string
	body []byte
}

type eventQueue []event

// Coalesce by name in FIFO order. On overflow, retain the newest state
// and report that the oldest distinct name was evicted.
func (q *eventQueue) push(name string, body []byte) bool {
	for i, e := range *q {
		if e.name == name {
			(*q)[i].body = body
			return true
		}
	}
	ok := len(*q) < maxEvents
	if !ok {
		shift(q)
	}
	*q = append(*q, event{name, body})
	return ok
}

// Emit queues a latest-value notification without waiting for I/O. ErrBusy
// means a different event was evicted and the sender should request a refresh.
// Use Call for lossless delivery or messages larger than a control fragment.
func (c *Conn) Emit(name string, value any) error {
	body, err := named(name, value, fragmentBytes)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx.Err() != nil {
		return ErrClosed
	}
	ok := c.outgoing.push(name, body)
	signal(c.wake)
	if !ok {
		return ErrBusy
	}
	return nil
}

// NeedsResync consumes the receive-side overflow indicator.
func (c *Conn) NeedsResync() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	lost := c.resync
	c.resync = false
	return lost
}

func (c *Conn) eventLoop() {
	defer c.wg.Done()
	defer func() {
		if recover() != nil {
			c.Close()
		}
	}()
	for {
		c.mu.Lock()
		if c.ctx.Err() != nil {
			c.mu.Unlock()
			return
		}
		if len(c.incoming) == 0 {
			c.mu.Unlock()
			select {
			case <-c.Closed():
				return
			case <-c.eventWake:
				continue
			}
		}
		e := shift(&c.incoming)
		c.mu.Unlock()
		_, data, _ := split(e.body)
		c.onEvent(c.ctx, e.name, data)
	}
}
