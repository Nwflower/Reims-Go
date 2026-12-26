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
		s.vms[normalizeVMRegistryKey("mac")].textActive[item.id] = item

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
				if old.textWaiters != 1 || old.dropWaiters != 1 {
					t.Fatal("polls did not start")
				}
				if change == "replace" {
					s.UnregisterVM(cfg.VMName)
				} else {
					cfg.Token = "new"
				}
				s.RegisterVM(cfg)
				cur := s.vms[key]
				seen, textPoll, dropPoll := cur.lastSeen, cur.lastTextPoll, cur.lastDropPoll
				time.Sleep(time.Second)
				if change != "rotate-timeout" {
					s.mu.Lock()
					cur.textQueue = append(cur.textQueue, &pendingTextInput{id: "1", text: "private"})
					cur.dropQueue = append(cur.dropQueue, &DropEvent{DropID: "1", CreatedAt: time.Now()})
					close(old.textNotify)
					close(old.dropNotify)
					s.mu.Unlock()
				}
				for range 2 {
					w := <-results
					if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
						t.Fatalf("stale poll returned %d %q", w.Code, w.Body.String())
					}
				}
				if old.textWaiters != 0 || old.dropWaiters != 0 || cur.textWaiters != 0 || cur.dropWaiters != 0 {
					t.Fatal("poll leaked a waiter or changed the new session's counters")
				}
				if cur.lastSeen != seen || cur.lastTextPoll != textPoll || cur.lastDropPoll != dropPoll {
					t.Fatal("stale poll refreshed new session timestamps")
				}
			})
		})
	}
}
