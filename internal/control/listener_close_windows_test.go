//go:build windows

package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// TestCloseSurvivesClientsRacingTheListener closes servers right after clients
// connect and leave. A listener that loses its close signal in that window
// leaves Drain and Close waiting forever, whatever deadline the caller set.
// The window is narrow, so several workers repeat it for a few seconds.
func TestCloseSurvivesClientsRacingTheListener(t *testing.T) {
	handler := func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
	const workers = 8
	deadline := time.Now().Add(4 * time.Second)
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			for attempt := 0; time.Now().Before(deadline) && !t.Failed(); attempt++ {
				pipe := fmt.Sprintf(`\\.\pipe\reims-go-control-close-race-%d-%d-%d`, time.Now().UnixNano(), worker, attempt)
				started := make(chan struct{}, 2)
				server, err := ListenWithOptions(pipe, handler, Options{
					OnSessionStart: func(string) { started <- struct{}{} },
				})
				if err != nil {
					t.Error(err)
					return
				}
				dial := func() (net.Conn, error) {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					return winio.DialPipeContext(ctx, pipe)
				}
				// The first client stays until it is accepted; the second
				// leaves at once, so it may reach the listener or not.
				first, err := dial()
				if err != nil {
					t.Errorf("attempt %d: first dial: %v", attempt, err)
					return
				}
				select {
				case <-started:
				case <-time.After(3 * time.Second):
					t.Errorf("attempt %d: the first client was not accepted", attempt)
				}
				_ = first.Close()
				if second, err := dial(); err == nil {
					_ = second.Close()
				}

				closed := make(chan struct{})
				go func() {
					_ = server.Close()
					close(closed)
				}()
				select {
				case <-closed:
				case <-time.After(5 * time.Second):
					t.Errorf("Close hung on attempt %d after clients raced the listener", attempt)
				}
			}
		})
	}
	wg.Wait()
}
