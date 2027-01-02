package vmmproto

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

type blockingWriteCloser struct {
	blockCh chan struct{}
	entered chan struct{}
	closed  chan struct{}
	written [][]byte
}

func (b *blockingWriteCloser) Write(p []byte) (int, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	select {
	case <-b.blockCh:
		cp := append([]byte(nil), p...)
		b.written = append(b.written, cp)
		return len(p), nil
	case <-b.closed:
		return 0, io.ErrClosedPipe
	}
}

func (b *blockingWriteCloser) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

type blockingPipeProcess struct {
	stdin   *blockingWriteCloser
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	pid     int
	exitCh  chan int
}

func (p *blockingPipeProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *blockingPipeProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *blockingPipeProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *blockingPipeProcess) PID() int              { return p.pid }
func (p *blockingPipeProcess) Wait() (int, error) {
	code := <-p.exitCh
	return code, nil
}
func (p *blockingPipeProcess) Kill() error {
	select {
	case p.exitCh <- 1:
	default:
	}
	_ = p.stdoutW.Close()
	_ = p.stderrW.Close()
	_ = p.stdin.Close()
	return nil
}

func TestControlClientQueuedCancelAndStdoutEOFWhileAlive(t *testing.T) {
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	bw := &blockingWriteCloser{
		blockCh: make(chan struct{}),
		entered: make(chan struct{}, 1),
		closed:  make(chan struct{}),
	}
	proc := &blockingPipeProcess{
		stdin:   bw,
		stdoutR: outR, stdoutW: outW,
		stderrR: errR, stderrW: errW,
		pid:    9901,
		exitCh: make(chan int, 1),
	}
	go func() {
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":9901}`+"\n")
	}()

	client, _, err := StartControlClient(context.Background(), proc, nil, nil)
	if err != nil {
		t.Fatalf("StartControlClient: %v", err)
	}
	defer func() {
		_ = proc.Kill()
		<-client.Done()
	}()

	// 1. Hold writeLoop blocked inside stdin.Write on call #1.
	call1Done := make(chan error, 1)
	go func() {
		ctx1, cancel1 := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel1()
		call1Done <- client.Call(ctx1, "status", nil, nil)
	}()
	<-bw.entered

	// 2. Queue RequestGracefulShutdown while writeLoop is blocked -> timeout MUST
	//    cancel BEFORE write (GracefulNotSent) and release acpiClaimed!
	acpiCtx, cancelACPI := context.WithTimeout(context.Background(), 25*time.Millisecond)
	outcome, err := client.RequestGracefulShutdown(acpiCtx, 25*time.Millisecond)
	cancelACPI()
	if outcome != GracefulNotSent || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued canceled ACPI = (%v, %v), want (GracefulNotSent, DeadlineExceeded)", outcome, err)
	}
	if client.acpiClaimed.Load() {
		t.Fatal("acpiClaimed must be released when queued write canceled before touching stdin")
	}
	// call #1 also timed out cleanly without deadlocking caller.
	if err := <-call1Done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked call #1 err = %v, want DeadlineExceeded", err)
	}

	// 3. Stdout EOF while process remains alive MUST close stream, unblock
	//    blocking stdin write, and fail new RPCs immediately without waiting for proc.Wait.
	_ = outW.Close()
	deadline := time.Now().Add(time.Second)
	for !client.isStreamClosed() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !client.isStreamClosed() {
		t.Fatal("expected stream closed after stdout EOF while process alive")
	}
	if err := client.Call(context.Background(), "status", nil, nil); err == nil {
		t.Fatal("expected RPC after stdout EOF to fail immediately")
	}
}

func TestTryCancelQueuedWriteWhenWriterWinsCancelFirst(t *testing.T) {
	// Deterministic check of all three state outcomes when caller arbitrates:
	// 1) writeLoop already transitioned Queued -> Canceled before caller ran:
	//    MUST report attempted=false (never misclassified as indeterminate).
	preCanceled := &writeJob{}
	preCanceled.state.Store(writeJobCanceled)
	if attempted := tryCancelQueuedWrite(preCanceled); attempted {
		t.Fatal("tryCancelQueuedWrite returned attempted=true for writer-canceled job")
	}
	if got := preCanceled.state.Load(); got != writeJobCanceled {
		t.Fatalf("state = %d, want writeJobCanceled", got)
	}

	// 2) Still queued -> caller wins Queued -> Canceled and reports attempted=false.
	queued := &writeJob{}
	queued.state.Store(writeJobQueued)
	if attempted := tryCancelQueuedWrite(queued); attempted {
		t.Fatal("tryCancelQueuedWrite returned attempted=true for queued job")
	}
	if got := queued.state.Load(); got != writeJobCanceled {
		t.Fatalf("state = %d, want writeJobCanceled", got)
	}

	// 3) writeLoop already authorized write (writeJobWriting) -> MUST report attempted=true.
	writing := &writeJob{}
	writing.state.Store(writeJobWriting)
	if attempted := tryCancelQueuedWrite(writing); !attempted {
		t.Fatal("tryCancelQueuedWrite returned attempted=false for writing job")
	}
}
