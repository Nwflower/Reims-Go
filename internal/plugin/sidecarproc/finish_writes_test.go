package sidecarproc

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type startedWriter struct {
	writer  io.Writer
	started chan struct{}
	once    sync.Once
}

func (w *startedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	return w.writer.Write(p)
}

func TestFinishWritesDeadline(t *testing.T) {
	for _, stage := range []string{"enqueue", "drain"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stdout, childOut := io.Pipe()
				defer childOut.Close()
				childIn, stdin := io.Pipe()
				defer childIn.Close()
				conn := NewRPCConn(stdout, stdin)
				defer conn.Close()

				if err := conn.Notify(t.Context(), "test/block", nil); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if stage == "enqueue" {
					for range cap(conn.writeSlots) {
						if err := conn.Notify(t.Context(), "test/queued", nil); err != nil {
							t.Fatal(err)
						}
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer cancel()
				if err := conn.FinishWrites(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("FinishWrites returned %v, want deadline exceeded", err)
				}
			})
		})
	}
}

func TestFinishWritesReportsWriteFailure(t *testing.T) {
	stdout, childOut := io.Pipe()
	defer childOut.Close()
	childIn, stdin := io.Pipe()
	defer childIn.Close()
	defer stdin.Close()
	writer := &startedWriter{writer: stdin, started: make(chan struct{})}
	conn := NewRPCConn(stdout, writer)
	defer conn.Close()

	if err := conn.Notify(t.Context(), "test/block", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer.started:
	case <-time.After(time.Second):
		t.Fatal("writer did not begin the queued frame")
	}

	finishResult := make(chan error, 1)
	finishCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() { finishResult <- conn.FinishWrites(finishCtx) }()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for len(conn.writeCh) != 1 {
		select {
		case err := <-finishResult:
			t.Fatalf("FinishWrites returned before the queued end marker failed: %v", err)
		case <-deadline.C:
			t.Fatal("FinishWrites did not queue its end marker")
		case <-ticker.C:
		}
	}

	if err := childIn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finishResult:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("FinishWrites returned %v, want a pipe write error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("FinishWrites did not return after the pipe write failed")
	}
	select {
	case <-conn.WriterDone():
	case <-time.After(time.Second):
		t.Fatal("writer did not exit after the pipe write failed")
	}
}

func TestFinishWritesRejectsSendsAfterSeal(t *testing.T) {
	stdout, childOut := io.Pipe()
	defer childOut.Close()
	childIn, stdin := io.Pipe()
	defer childIn.Close()
	defer stdin.Close()
	writer := &startedWriter{writer: stdin, started: make(chan struct{})}
	conn := NewRPCConn(stdout, writer)
	defer conn.Close()

	if err := conn.Notify(t.Context(), "test/block", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer.started:
	case <-time.After(time.Second):
		t.Fatal("writer did not begin the queued frame")
	}

	finishResult := make(chan error, 1)
	go func() { finishResult <- conn.FinishWrites(t.Context()) }()
	<-conn.writeSealed

	assertRejected := func(stage string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err := conn.Notify(ctx, "test/late", nil); !errors.Is(err, errRPCWriteClosed) {
			t.Fatalf("Notify during %s returned %v, want write side closed", stage, err)
		}
		if err := conn.Call(ctx, "test/late", nil, nil); !errors.Is(err, errRPCWriteClosed) {
			t.Fatalf("Call during %s returned %v, want write side closed", stage, err)
		}
	}
	assertRejected("FinishWrites")

	readerDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, childIn)
		close(readerDone)
	}()
	select {
	case err := <-finishResult:
		if err != nil {
			t.Fatalf("FinishWrites returned %v, want success", err)
		}
	case <-time.After(time.Second):
		t.Fatal("FinishWrites did not complete after the pipe was drained")
	}
	assertRejected("completed FinishWrites")
	select {
	case <-conn.WriterDone():
	case <-time.After(time.Second):
		t.Fatal("writer did not exit after FinishWrites")
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-readerDone:
	case <-time.After(time.Second):
		t.Fatal("pipe reader did not exit after closing the writer")
	}
}

func TestFinishWritesReturnsOnCloseDuringBlockedWrite(t *testing.T) {
	for _, stage := range []string{"drain", "full-queue"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stdout, childOut := io.Pipe()
				defer childOut.Close()
				childIn, stdin := io.Pipe()
				defer stdin.Close()
				defer childIn.Close()
				conn := NewRPCConn(stdout, stdin)
				defer conn.Close()

				if err := conn.Notify(t.Context(), "test/block", nil); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if stage == "full-queue" {
					for range cap(conn.writeSlots) {
						if err := conn.Notify(t.Context(), "test/queued", nil); err != nil {
							t.Fatal(err)
						}
					}
				}

				done := make(chan error, 1)
				go func() { done <- conn.FinishWrites(t.Context()) }()
				synctest.Wait()

				if err := childOut.Close(); err != nil {
					t.Fatal(err)
				}
				<-conn.Done()
				synctest.Wait()

				select {
				case err := <-done:
					if !errors.Is(err, errRPCWriteClosed) {
						t.Fatalf("FinishWrites returned %v, want write side closed", err)
					}
				default:
					t.Fatal("FinishWrites stayed blocked after peer closed stdout")
				}

				// Unblock the writer pipe so the writer goroutine exits cleanly.
				_ = childIn.Close()
				<-conn.WriterDone()
			})
		})
	}
}

func TestFinishWritesRetryAfterFullQueueCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stdout, childOut := io.Pipe()
		defer childOut.Close()
		childIn, stdin := io.Pipe()
		defer stdin.Close()
		defer childIn.Close()
		conn := NewRPCConn(stdout, stdin)
		defer conn.Close()

		if err := conn.Notify(t.Context(), "test/block", nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for range cap(conn.writeSlots) {
			if err := conn.Notify(t.Context(), "test/queued", nil); err != nil {
				t.Fatal(err)
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- conn.FinishWrites(ctx) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("first FinishWrites returned %v, want context canceled", err)
		}

		readerDone := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, childIn)
			close(readerDone)
		}()
		if err := conn.FinishWrites(t.Context()); err != nil {
			t.Fatalf("retry FinishWrites returned %v, want nil", err)
		}
		<-conn.WriterDone()

		_ = stdin.Close()
		<-readerDone
	})
}

func TestWriteFailureSealsBeforeWriterDone(t *testing.T) {
	for range 64 {
		stdout, childOut := io.Pipe()
		childIn, stdin := io.Pipe()
		conn := NewRPCConn(stdout, stdin)

		if err := conn.Notify(t.Context(), "test/first", nil); err != nil {
			t.Fatal(err)
		}

		resCh := make(chan error, 2)
		go func() {
			<-conn.WriterDone()
			resCh <- conn.Notify(t.Context(), "test/late", nil)
			resCh <- conn.FinishWrites(t.Context())
		}()

		if err := childIn.Close(); err != nil {
			t.Fatal(err)
		}
		notifyErr := <-resCh
		finishErr := <-resCh
		_ = childOut.Close()
		<-conn.Done()
		_ = stdin.Close()

		if !errors.Is(notifyErr, errRPCWriteClosed) {
			t.Fatalf("Notify after WriterDone returned %v, want write side closed", notifyErr)
		}
		if !errors.Is(finishErr, io.ErrClosedPipe) {
			t.Fatalf("FinishWrites after write failure returned %v, want pipe error", finishErr)
		}
	}
}
