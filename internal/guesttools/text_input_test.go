package guesttools

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestTextInputConcurrentAckWaitsForPaste(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := NewServer(&memClipboard{})
		s.RegisterVM(VMConfig{VMName: "mac", Token: "token"})
		item := &pendingTextInput{id: "1", ackCh: make(chan struct{}), doneCh: make(chan struct{})}
		s.vms[normalizeVMRegistryKey("mac")].texts.active[item.id] = item

		const count = 32
		start := make(chan struct{})
		results := make(chan int, count)
		for range count {
			go func() {
				req := httptest.NewRequest(http.MethodPost, "/v1/text-input/ack?id=1", nil)
				req.Header.Set("Authorization", "Bearer token")
				w := httptest.NewRecorder()
				<-start
				s.handleTextInputAck(w, req)
				results <- w.Code
			}()
		}
		close(start)
		synctest.Wait()
		select {
		case <-item.ackCh:
		default:
			t.Fatal("host did not receive ACK")
		}
		if len(results) != 0 {
			t.Fatal("ACK returned before host completed paste")
		}
		close(item.doneCh)
		for range count {
			if code := <-results; code != http.StatusOK {
				t.Fatalf("ACK status = %d", code)
			}
		}
	})
}

func TestLongPollRejectsStaleSession(t *testing.T) {
	for _, change := range []string{"rotate", "replace", "rotate-timeout"} {
		t.Run(change, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := NewServer(&memClipboard{})
				cfg := VMConfig{VMName: "mac", Token: "old"}
				s.RegisterVM(cfg)
				key := normalizeVMRegistryKey(cfg.VMName)
				old := s.vms[key]
				results := make(chan *httptest.ResponseRecorder, 2)
				for path, handler := range map[string]http.HandlerFunc{
					"/v1/text-input":  s.handleTextInput,
					"/v1/drop-events": s.handleDropEvents,
				} {
					go func() {
						req := httptest.NewRequest(http.MethodGet, path+"?wait=5", nil)
						req.Header.Set("Authorization", "Bearer old")
						w := httptest.NewRecorder()
						handler(w, req)
						results <- w
					}()
				}
				synctest.Wait()
				if old.texts.waiters != 1 || old.drops.waiters != 1 {
					t.Fatal("polls did not start")
				}
				if change == "replace" {
					s.UnregisterVM(cfg.VMName)
				} else {
					cfg.Token = "new"
				}
				s.RegisterVM(cfg)
				cur := s.vms[key]
				seen, textPoll, dropPoll := cur.lastSeen(), cur.texts.lastPoll, cur.drops.lastPoll
				time.Sleep(time.Second)
				if change != "rotate-timeout" {
					s.mu.Lock()
					cur.texts.pending = append(cur.texts.pending, &pendingTextInput{id: "1", text: "private"})
					cur.drops.pending = append(cur.drops.pending, &DropEvent{DropID: "1", CreatedAt: time.Now()})
					close(old.texts.notify)
					close(old.drops.notify)
					s.mu.Unlock()
				}
				for range 2 {
					w := <-results
					if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
						t.Fatalf("stale poll returned %d %q", w.Code, w.Body.String())
					}
				}
				if old.texts.waiters != 0 || old.drops.waiters != 0 || cur.texts.waiters != 0 || cur.drops.waiters != 0 {
					t.Fatal("poll leaked a waiter or changed the new session's counters")
				}
				if cur.lastSeen() != seen || cur.texts.lastPoll != textPoll || cur.drops.lastPoll != dropPoll {
					t.Fatal("stale poll refreshed new session timestamps")
				}
			})
		})
	}
}
