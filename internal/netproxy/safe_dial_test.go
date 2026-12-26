package netproxy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsDisallowedPublicIP(t *testing.T) {
	disallowed := []string{
		"0.0.0.0",
		"0.0.0.1",
		"0.255.255.255",
		"127.0.0.1",
		"127.0.0.2",
		"::1",
		"::ffff:127.0.0.1",
		"::ffff:10.0.0.1",
		"::ffff:0.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"fe80::1",
		"fec0::1",
		"feff::ffff",
		"fc00::1",
		"fd12:3456:789a::1",
		"100.64.0.1",
		"::",
		"224.0.0.1",
		"ff02::1",
		"198.18.0.1",
		"192.0.2.1",
		"2001:db8::1",
		"240.0.0.1",
	}
	for _, raw := range disallowed {
		ip := net.ParseIP(raw)
		if !IsDisallowedPublicIP(ip) {
			t.Errorf("IsDisallowedPublicIP(%s) = false, want true", raw)
		}
	}
	if !IsDisallowedPublicIP(nil) {
		t.Error("IsDisallowedPublicIP(nil) = false, want true")
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
	}
	for _, raw := range allowed {
		ip := net.ParseIP(raw)
		if IsDisallowedPublicIP(ip) {
			t.Errorf("IsDisallowedPublicIP(%s) = true, want false", raw)
		}
	}
}

func TestSafeDialContextBlocksDNSRebindingAndScopedLoopbackExemption(t *testing.T) {
	pinned := &LoopbackEndpoint{
		Host:  "127.0.0.1",
		Port:  "8080",
		Addrs: []netip.Addr{netip.MustParseAddr("127.0.0.1")},
	}
	dial := SafeDialContext(&net.Dialer{}, pinned, func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "rebind.example":
			// Even when resolving to the exact pinned loopback IP, another
			// hostname must NOT inherit the literal loopback exemption.
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		case "mixed.example":
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("10.0.0.5")}}, nil
		case "mapped.example":
			return []net.IPAddr{{IP: net.ParseIP("::ffff:169.254.169.254")}}, nil
		default:
			return nil, errors.New("unexpected host")
		}
	})
	for _, target := range []string{
		"127.0.0.1:443",
		"127.0.0.1:9999",
		"[::1]:8080",
		"rebind.example:8080",
		"mixed.example:443",
		"mapped.example:443",
	} {
		conn, err := dial(context.Background(), "tcp", target)
		if conn != nil {
			conn.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("dial(%s) = (%v, %v), want internal-address rejection", target, conn, err)
		}
	}
}

func TestResolveLoopbackEndpointValidatesLocalhost(t *testing.T) {
	ep, err := ResolveLoopbackEndpoint(context.Background(), "http://localhost:8080/f", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("::1")}}, nil
	})
	if err != nil || ep == nil || ep.Host != "localhost" || ep.Port != "8080" || len(ep.Addrs) != 2 {
		t.Fatalf("ResolveLoopbackEndpoint(localhost) = (%+v, %v)", ep, err)
	}

	if _, err := ResolveLoopbackEndpoint(context.Background(), "http://localhost:8080/f", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}, {IP: net.ParseIP("192.168.1.10")}}, nil
	}); err == nil {
		t.Fatal("localhost resolving to private LAN IP must be rejected")
	}
}

func TestSafeDialContextSharesOverallDeadlineAcrossDNS(t *testing.T) {
	// 1. Slow DNS alone expires the shared deadline.
	dial := SafeDialContext(&net.Dialer{Timeout: 40 * time.Millisecond}, nil, func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	start := time.Now()
	_, err := dial(context.Background(), "tcp", "slow.example:443")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("shared dial deadline took %v, expected ~40ms", elapsed)
	}

	// 2. Time spent in DNS lookup reduces the remaining budget for subsequent dial attempts.
	var remainingAtDial atomic.Int64
	dialWithBudget := safeDialContextWith(120*time.Millisecond, 25*time.Millisecond, nil, func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		time.Sleep(60 * time.Millisecond)
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("8.8.8.8")}}, nil
	}, func(ctx context.Context, _, _ string) (net.Conn, error) {
		if dl, ok := ctx.Deadline(); ok {
			remainingAtDial.CompareAndSwap(0, int64(time.Until(dl)))
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	_, err = dialWithBudget(context.Background(), "tcp", "budget.example:443")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("budget dial err = %v, want context.DeadlineExceeded", err)
	}
	rem := time.Duration(remainingAtDial.Load())
	if rem <= 0 || rem > 80*time.Millisecond {
		t.Fatalf("remaining budget at dial = %v, want (0, 80ms] after 60ms DNS lookup out of 120ms total", rem)
	}
}

func TestSafeDialContextDualStackFallback(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c2.Close()

	dial := safeDialContextWith(2*time.Second, 20*time.Millisecond, nil, func(_ context.Context, _ string) ([]net.IPAddr, error) {
		// Blackholed IPv6 first, healthy IPv4 second.
		return []net.IPAddr{
			{IP: net.ParseIP("2606:4700:4700::1111")},
			{IP: net.ParseIP("1.1.1.1")},
		}, nil
	}, func(ctx context.Context, _, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return c1, nil
	})

	start := time.Now()
	conn, err := dial(context.Background(), "tcp", "dual.example:443")
	if err != nil {
		t.Fatalf("dual-stack fallback failed: %v", err)
	}
	_ = conn.Close()
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("dual-stack fallback took %v, expected fast IPv4 fallback", elapsed)
	}
}

func TestSafeTransportBypassesProxy(t *testing.T) {
	tr := SafeTransport(5*time.Second, nil)
	if tr.Proxy != nil {
		t.Fatal("SafeTransport must dial directly through SafeDialContext instead of delegating to an unverified proxy")
	}
	if tr.DialContext == nil {
		t.Fatal("SafeTransport must install SafeDialContext")
	}
}

type trackedConn struct {
	net.Conn
	id        string
	closeOnce sync.Once
	closed    atomic.Bool
	closedCh  chan struct{}
}

func newTrackedConn(id string) (*trackedConn, net.Conn) {
	c1, c2 := net.Pipe()
	return &trackedConn{
		Conn:     c1,
		id:       id,
		closedCh: make(chan struct{}),
	}, c2
}

func (c *trackedConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		err = c.Conn.Close()
		close(c.closedCh)
	})
	return err
}

func TestSafeDialContextDualStackRaceClosesLoser(t *testing.T) {
	v6Conn, v6Peer := newTrackedConn("v6")
	defer v6Peer.Close()
	v4Conn, v4Peer := newTrackedConn("v4")
	defer v4Peer.Close()

	var started atomic.Int32
	bothStarted := make(chan struct{})
	var closeBarrier sync.Once

	dial := safeDialContextWith(2*time.Second, 10*time.Millisecond, nil, func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("2606:4700:4700::1111")},
			{IP: net.ParseIP("1.1.1.1")},
		}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		// Hold both attempts until both are running so they race to succeed concurrently.
		if started.Add(1) == 2 {
			closeBarrier.Do(func() { close(bothStarted) })
		}
		<-bothStarted
		if strings.HasPrefix(addr, "[2606:") {
			return v6Conn, nil
		}
		return v4Conn, nil
	})

	winner, err := dial(context.Background(), "tcp", "race.example:443")
	if err != nil {
		t.Fatalf("dual-stack race dial failed: %v", err)
	}
	tcWinner, ok := winner.(*trackedConn)
	if !ok {
		t.Fatalf("unexpected winner conn type %T", winner)
	}
	loser := v4Conn
	if tcWinner == v4Conn {
		loser = v6Conn
	}

	select {
	case <-loser.closedCh:
	case <-time.After(time.Second):
		t.Fatalf("losing connection %s was leaked (never closed)", loser.id)
	}
	if tcWinner.closed.Load() {
		t.Fatalf("winning connection %s must remain open for caller", tcWinner.id)
	}
	_ = winner.Close()
}

func TestSafeDialContextCancelClosesLateConn(t *testing.T) {
	conn, peer := newTrackedConn("late")
	defer peer.Close()

	ctx, cancel := context.WithCancel(context.Background())
	dial := safeDialContextWith(2*time.Second, 10*time.Millisecond, nil, func(_ context.Context, _ string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("2606:4700:4700::1111")},
			{IP: net.ParseIP("1.1.1.1")},
		}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "[2606:") {
			cancel()
			// Simulate a dialStep that returns a live conn right as ctx cancels.
			return conn, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})

	got, err := dial(ctx, "tcp", "cancel.example:443")
	if err == nil || got != nil {
		if got != nil {
			_ = got.Close()
		}
		t.Fatalf("dial after cancel = (%v, %v), want (nil, error)", got, err)
	}
	select {
	case <-conn.closedCh:
	case <-time.After(time.Second):
		t.Fatal("late connection on canceled context was leaked (never closed)")
	}
}
