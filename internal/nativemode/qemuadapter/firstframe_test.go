package qemuadapter

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

func firstFrameAdapter(t testing.TB, srv *fakeQMPServer, polls int) (*Adapter, *int) {
	t.Helper()
	verified, probes := 0, 0
	a := New(Config{
		QMPNetwork: "tcp",
		QMPAddress: srv.ln.Addr().String(),
		VerifyQMPPeer: func(net.Conn) error {
			verified++
			return nil
		},
		ProbeHostWindow: func(uint32) (uint64, bool, bool) {
			probes++
			return 1, probes%polls == 0, false
		},
	})
	a.current = &qemuSession{RuntimeSession: supervisor.NewRuntimeSession(1, 100, 1)}
	t.Cleanup(a.Close)
	return a, &verified
}

func TestQEMUFirstFrameReuseAndReconnect(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		drop, queries, connections int32
	}{
		{"steady", 0, 10, 1},
		{"disconnect", 5, 11, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startFakeQMPServer(t, nil, nil)
			srv.dropQuery.Store(tc.drop)
			a, verified := firstFrameAdapter(t, srv, 10)
			if _, err := a.WaitFirstFrame(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			srv.waitClosed(t, tc.connections)
			if srv.queries.Load() != tc.queries || srv.handshakes.Load() != tc.connections ||
				*verified != int(tc.connections) {
				t.Fatalf("queries=%d handshakes=%d verified=%d closed=%d", srv.queries.Load(), srv.handshakes.Load(), *verified, srv.closed.Load())
			}
		})
	}
}

func (s *fakeQMPServer) waitClosed(t *testing.T, want int32) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for s.closed.Load() < want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := s.closed.Load(); got != want {
		t.Fatalf("closed connections=%d, want %d", got, want)
	}
}

func TestQEMUFirstFrameClosesOnCancelOrExit(t *testing.T) {
	for _, want := range []error{context.Canceled, firstframe.ErrDisconnected} {
		srv := startFakeQMPServer(t, nil, nil)
		a, _ := firstFrameAdapter(t, srv, 1)
		ctx, cancel := context.WithCancel(t.Context())
		a.cfg.ProbeHostWindow = func(uint32) (uint64, bool, bool) {
			if want == context.Canceled {
				cancel()
				return 0, false, false
			}
			// The OS may still report a visible window just after the process exits.
			a.current.MarkExited(1, nil)
			return 1, true, true
		}
		_, err := a.WaitFirstFrame(ctx, 1)
		cancel()
		if !errors.Is(err, want) {
			t.Fatalf("WaitFirstFrame returned %v, want %v", err, want)
		}
		srv.waitClosed(t, 1)
	}
}

func BenchmarkQEMUFirstFrame(b *testing.B) {
	for _, polls := range []int{10, 301} {
		b.Run(fmt.Sprintf("%d-polls", polls), func(b *testing.B) {
			srv := startFakeQMPServer(b, nil, nil)
			a, _ := firstFrameAdapter(b, srv, polls)
			b.ReportAllocs()
			for b.Loop() {
				// Skip only the 100 ms pacing delay, keeping real loopback QMP I/O.
				if _, err := a.waitFirstFrame(b.Context(), 1, time.Nanosecond); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(srv.handshakes.Load())/float64(b.N), "handshakes/op")
			b.ReportMetric(float64(srv.queries.Load())/float64(b.N), "queries/op")
		})
	}
}
