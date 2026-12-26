package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsTransportErrorClassification(t *testing.T) {
	if IsTransportError(nil) {
		t.Fatal("nil error reported as transport error")
	}
	if IsTransportError(errors.New("plain")) {
		t.Fatal("plain error reported as transport error")
	}

	addr, _ := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		switch req.Execute {
		case "fail":
			return map[string]any{"error": map[string]string{"class": "CommandNotFound", "desc": "unknown"}}, false
		case "quit":
			return map[string]any{"return": map[string]any{}}, true
		default:
			return map[string]any{"return": map[string]any{}}, false
		}
	})
	conn, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	_, err = conn.Query("fail", nil)
	if err == nil || !strings.Contains(err.Error(), "CommandNotFound") {
		t.Fatalf("protocol error = %v", err)
	}
	if IsTransportError(err) {
		t.Fatalf("protocol error reported as transport error: %v", err)
	}
	if _, err := conn.Query("ping", nil); err != nil {
		t.Fatalf("Query after protocol error: %v", err)
	}

	// The server closes the socket right after replying to quit.
	if err := conn.Execute("quit", nil); err != nil {
		t.Fatalf("quit: %v", err)
	}
	_, err = conn.Query("ping", nil)
	if err == nil || !IsTransportError(err) {
		t.Fatalf("closed-by-server error = %v, transport=%v", err, IsTransportError(err))
	}

	closedAddr, _ := startMockQMP(t, func(req mockQMPReq) (map[string]any, bool) {
		return map[string]any{"return": map[string]any{}}, false
	})
	closed, err := Dial(context.Background(), "tcp", closedAddr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	err = closed.Execute("ping", nil)
	if !IsTransportError(err) || !errors.Is(err, net.ErrClosed) {
		t.Fatalf("closed socket error = %v, transport=%v", err, IsTransportError(err))
	}
}

func TestIsTransportErrorRejectsUnsentCommand(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := &Conn{}
	_, err := c.QueryContext(ctx, "query-status", nil, time.Second)
	if err == nil || !isUnsentCommandErr(err) || IsTransportError(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("unsent error = %v, unsent=%v transport=%v canceled=%v",
			err, isUnsentCommandErr(err), IsTransportError(err), errors.Is(err, context.Canceled))
	}
}

func TestConnReusesConnectionAcrossQueriesAndSkipsEvents(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var accepts atomic.Int32
	var mu sync.Mutex
	var commands []string
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			go func(nc net.Conn) {
				defer nc.Close()
				_, _ = io.WriteString(nc, `{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":0}}}}`+"\n")
				sc := bufio.NewScanner(nc)
				for sc.Scan() {
					var req struct {
						Execute string `json:"execute"`
					}
					if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
						return
					}
					mu.Lock()
					commands = append(commands, req.Execute)
					mu.Unlock()
					if req.Execute == "qmp_capabilities" {
						_, _ = io.WriteString(nc, `{"return":{}}`+"\n")
						continue
					}
					// Interleave async events before the actual reply.
					_, _ = io.WriteString(nc, `{"event":"RTC_CHANGE","data":{"offset":0}}`+"\n")
					_, _ = io.WriteString(nc, `{"event":"VSERPORT_CHANGE","data":{"id":"p0","open":true}}`+"\n")
					_, _ = fmt.Fprintf(nc, `{"return":%q}`+"\n", "ok-"+req.Execute)
				}
			}(nc)
		}
	}()

	ctx := context.Background()
	c, err := Dial(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	for i := range 3 {
		got, err := c.QueryWithTimeout("ping", nil, time.Second)
		if err != nil {
			t.Fatalf("query %d: %v", i, err)
		}
		if string(got) != `"ok-ping"` {
			t.Fatalf("query %d returned %s", i, got)
		}
	}
	if err := c.ExecuteWithTimeout("query-status", nil, time.Second); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("accepted %d connections, want 1", got)
	}
	mu.Lock()
	recorded := append([]string(nil), commands...)
	mu.Unlock()
	want := []string{"qmp_capabilities", "ping", "ping", "ping", "query-status"}
	if !slices.Equal(recorded, want) {
		t.Fatalf("commands = %v, want %v", recorded, want)
	}
}

func TestConnClearsDeadlineAfterReply(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var accepts atomic.Int32
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			go func(nc net.Conn) {
				defer nc.Close()
				_, _ = io.WriteString(nc, `{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":0}}}}`+"\n")
				sc := bufio.NewScanner(nc)
				for sc.Scan() {
					var req struct {
						Execute string `json:"execute"`
					}
					if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
						return
					}
					if req.Execute == "fail" {
						_, _ = io.WriteString(nc, `{"error":{"class":"CommandNotFound","desc":"unknown"}}`+"\n")
						continue
					}
					_, _ = io.WriteString(nc, `{"return":{}}`+"\n")
				}
			}(nc)
		}
	}()

	c, err := Dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	// A short per-command timeout must not linger on the reused socket,
	// whether the command produced a return or a QMP protocol error.
	if _, err := c.QueryWithTimeout("ping", nil, 150*time.Millisecond); err != nil {
		t.Fatalf("first query: %v", err)
	}
	if _, err := c.QueryWithTimeout("fail", nil, 150*time.Millisecond); err == nil || IsTransportError(err) {
		t.Fatalf("protocol failure = %v, want non-transport error", err)
	}
	time.Sleep(350 * time.Millisecond)
	if _, err := c.QueryWithTimeout("ping", nil, time.Second); err != nil {
		t.Fatalf("query after idle past the previous timeout: %v", err)
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("accepted %d connections, want 1", got)
	}
}

type deadlineRecorder struct {
	net.Conn
	mu       sync.Mutex
	deadline time.Time
}

func (r *deadlineRecorder) SetDeadline(deadline time.Time) error {
	r.mu.Lock()
	r.deadline = deadline
	r.mu.Unlock()
	return r.Conn.SetDeadline(deadline)
}

func (r *deadlineRecorder) lastDeadline() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.deadline
}

func TestConnClearsDeadlineOnCleanReply(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		sc := bufio.NewScanner(server)
		for sc.Scan() {
			var req struct {
				Execute string `json:"execute"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			if req.Execute == "fail" {
				_, _ = io.WriteString(server, `{"error":{"class":"GenericError","desc":"bad"}}`+"\n")
				continue
			}
			_, _ = io.WriteString(server, `{"return":{}}`+"\n")
		}
	}()
	recorder := &deadlineRecorder{Conn: client}
	c := &Conn{nc: recorder, scanner: bufio.NewScanner(recorder)}
	c.scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	if _, err := c.QueryWithTimeout("ping", nil, time.Second); err != nil {
		t.Fatalf("query: %v", err)
	}
	if deadline := recorder.lastDeadline(); !deadline.IsZero() {
		t.Fatalf("deadline after return reply = %v, want cleared", deadline)
	}
	if _, err := c.QueryWithTimeout("fail", nil, time.Second); err == nil || IsTransportError(err) {
		t.Fatalf("protocol failure = %v, want non-transport error", err)
	}
	if deadline := recorder.lastDeadline(); !deadline.IsZero() {
		t.Fatalf("deadline after error reply = %v, want cleared", deadline)
	}
}

func TestTransportErrorPreservesContextCancellation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan struct{})
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		defer nc.Close()
		_, _ = io.WriteString(nc, `{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":0}}}}`+"\n")
		sc := bufio.NewScanner(nc)
		for sc.Scan() {
			var req struct {
				Execute string `json:"execute"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			if req.Execute == "qmp_capabilities" {
				_, _ = io.WriteString(nc, `{"return":{}}`+"\n")
				continue
			}
			// Leave query-status unanswered to exercise cancellation.
			close(received)
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	c, err := Dial(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer c.Close()
	go func() {
		<-received
		cancel()
	}()
	_, err = c.QueryContext(ctx, "query-status", nil, 5*time.Second)
	if !errors.Is(err, context.Canceled) || !IsTransportError(err) {
		t.Fatalf("canceled query = %v, canceled=%v transport=%v",
			err, errors.Is(err, context.Canceled), IsTransportError(err))
	}
}
