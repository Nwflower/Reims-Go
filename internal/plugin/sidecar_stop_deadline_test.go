package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSidecarStopChild(t *testing.T) {
	mode := os.Getenv("REIMS_TEST_SIDECAR_STOP_MODE")
	if mode == "" {
		return
	}

	reader := bufio.NewReader(os.Stdin)
	headers := textproto.NewReader(reader)
	readLength := func() int64 {
		t.Helper()
		header, err := headers.ReadMIMEHeader()
		if err != nil {
			t.Fatal(err)
		}
		length, err := strconv.ParseInt(header.Get("Content-Length"), 10, 64)
		if err != nil || length <= 0 || length > maxRPCFrameBytes {
			t.Fatalf("invalid Content-Length %q", header.Get("Content-Length"))
		}
		return length
	}
	type request struct {
		ID     json.RawMessage
		Method string
	}
	readRequest := func() request {
		t.Helper()
		frame := make([]byte, readLength())
		if _, err := io.ReadFull(reader, frame); err != nil {
			t.Fatal(err)
		}
		var req request
		if err := json.Unmarshal(frame, &req); err != nil {
			t.Fatal(err)
		}
		return req
	}
	writeFrame := func(body string) {
		t.Helper()
		if _, err := fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(body), body); err != nil {
			t.Fatal(err)
		}
	}
	init := readRequest()
	if init.Method != "plugin/initialize" {
		t.Fatalf("got %q, want plugin/initialize", init.Method)
	}
	writeFrame(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"pluginApi":"1.0.0"}}`, init.ID))

	if mode == "closed-stdout-graceful" {
		req := readRequest()
		if req.Method != "test/close-stdout" {
			t.Fatalf("got %q, want test/close-stdout", req.Method)
		}
		if err := os.Stdout.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.ReadByte(); err != io.EOF {
			t.Fatalf("expected EOF after closing stdout, got %v", err)
		}
		os.Exit(0)
	}
	if strings.HasPrefix(mode, "blocked-write") {
		if length := readLength(); length < 2<<20 {
			t.Fatalf("expected a frame larger than the pipe buffer, got %d bytes", length)
		}
		if _, err := reader.ReadByte(); err != nil {
			t.Fatal(err)
		}
	} else {
		shutdown := readRequest()
		if shutdown.Method != "plugin/shutdown" || len(shutdown.ID) != 0 {
			t.Fatalf("expected a shutdown notification, got %+v", shutdown)
		}
		if _, err := reader.ReadByte(); err != io.EOF {
			t.Fatalf("expected EOF after shutdown, got %v", err)
		}
		if mode == "graceful" {
			os.Exit(0)
		}
	}
	writeFrame(`{"jsonrpc":"2.0","method":"test/blocked"}`)
	<-t.Context().Done()
}

func TestSidecarStopDeadline(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The race runtime's default exit delay exceeds the graceful shutdown window.
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	for _, mode := range []string{"blocked-write", "blocked-write-no-job", "blocked-write-queue", "blocked-exit", "graceful", "closed-stdout-graceful"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("REIMS_TEST_SIDECAR_STOP_MODE", mode)
			blocked := make(chan struct{})
			onExit := make(chan struct{})
			sup := NewSidecarSupervisor(SidecarOptions{
				PluginID: "test.stop.deadline",
				ExePath:  exe,
				Args:     []string{"-test.run=^TestSidecarStopChild$", "-test.timeout=15s"},
				DataDir:  t.TempDir(),
				ExtraHandlers: map[string]RPCRequestHandler{
					"test/blocked": func(context.Context, json.RawMessage) (any, error) {
						close(blocked)
						return nil, nil
					},
				},
				OnExit: func() { close(onExit) },
			})
			if err := sup.EnsureStarted(t.Context()); err != nil {
				t.Fatal(err)
			}
			sup.mu.Lock()
			inst := sup.cur
			sup.mu.Unlock()
			origJob := inst.job
			t.Cleanup(func() {
				origJob.Close()
				select {
				case <-inst.exited:
				case <-time.After(time.Second):
					t.Error("Sidecar did not exit after closing the job")
				}
			})
			if mode == "closed-stdout-graceful" {
				if err := inst.rpc.Notify(t.Context(), "test/close-stdout", nil); err != nil {
					t.Fatal(err)
				}
				select {
				case <-inst.rpc.Done():
				case <-time.After(time.Second):
					t.Fatal("Sidecar did not observe closed stdout before Stop")
				}
			}
			if mode == "blocked-write" || mode == "blocked-write-no-job" {
				if err := inst.rpc.Notify(t.Context(), "test/largeFrame", strings.Repeat("x", 2<<20)); err != nil {
					t.Fatal(err)
				}
				select {
				case <-blocked:
				case <-time.After(time.Second):
					t.Fatal("Sidecar did not begin reading the large frame")
				}
				if mode == "blocked-write-no-job" {
					inst.job = nil
				}
			}
			if mode == "blocked-write-queue" {
				if err := inst.rpc.Notify(t.Context(), "test/largeFrame", strings.Repeat("x", 2<<20)); err != nil {
					t.Fatal(err)
				}
				select {
				case <-blocked:
				case <-time.After(time.Second):
					t.Fatal("Sidecar did not begin reading the large frame")
				}
				for range 64 {
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					err := inst.rpc.Notify(ctx, "test/queued", nil)
					cancel()
					if err != nil {
						t.Fatalf("filling the send queue: %v", err)
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
				err := inst.rpc.Notify(ctx, "test/blockedQueue", nil)
				cancel()
				if err != context.DeadlineExceeded {
					t.Fatalf("Notify with a full send queue returned %v, want deadline exceeded", err)
				}
			}

			stopStarted := time.Now()
			stopped := make(chan struct{})
			go func() {
				sup.Stop()
				close(stopped)
			}()
			select {
			case <-stopped:
			case <-time.After(2300 * time.Millisecond):
				t.Fatal("Stop exceeded the 1.8s budget plus 500ms scheduling allowance")
			}
			if elapsed := time.Since(stopStarted); elapsed > 2300*time.Millisecond {
				t.Fatalf("Stop took %s, want at most 2.3s", elapsed)
			}
			select {
			case <-inst.exited:
			default:
				t.Fatal("Stop returned before the Sidecar was reaped")
			}
			select {
			case <-inst.rpc.WriterDone():
			default:
				t.Fatal("Stop returned with the writer still running")
			}
			wantSuccess := mode == "graceful" || mode == "closed-stdout-graceful"
			if state := inst.cmd.ProcessState; state == nil || state.Success() != wantSuccess {
				t.Fatalf("unexpected Sidecar exit status: %v", state)
			}
			if mode == "blocked-exit" {
				select {
				case <-blocked:
				case <-time.After(time.Second):
					t.Fatal("Sidecar did not receive shutdown and EOF before it was killed")
				}
			}
			select {
			case <-onExit:
			case <-time.After(time.Second):
				t.Fatal("Sidecar exit callback did not finish")
			}
		})
	}
}
