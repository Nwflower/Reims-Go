package vmmdriver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestControlClientEventsLatchAndWindowGenInvalidation(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeVMMProcess{
		stdinR: inR, stdinW: inW,
		stdoutR: outR, stdoutW: outW,
		stderrR: errR, stderrW: errW,
		pid:    7771,
		exitCh: make(chan int, 1),
	}

	go func() {
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":7771}`+"\n")
		// Orphan first_frame without window_state MUST be rejected.
		_, _ = io.WriteString(outW, `{"event":"display.first_frame","window_gen":1,"width":640,"height":480,"frame_count":1,"window_created":true,"fullscreen_presented":true}`+"\n")
		// Establish window_gen 1 via display.window_state, then emit valid first_frame.
		_, _ = io.WriteString(outW, `{"event":"display.window_state","window_gen":1,"window_created":true,"fullscreen":true,"hwnd":111111}`+"\n")
		_, _ = io.WriteString(outW, `{"event":"display.first_frame","window_gen":1,"width":1920,"height":1080,"frame_count":1,"window_created":true,"fullscreen_presented":true}`+"\n")
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var req struct {
				ID     uint64 `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil {
				continue
			}
			switch req.Method {
			case "hello":
				p.writeResp(req.ID, true, map[string]any{
					"protocol":     1,
					"version":      "0.2.0",
					"pid":          7771,
					"capabilities": []string{"display.first_frame", "display.window_state", "input.hotkey"},
				}, "")
			case "display.info":
				p.writeResp(req.ID, true, map[string]any{
					"window_gen":     2,
					"width":          2560,
					"height":         1440,
					"active":         true,
					"frame_count":    5,
					"window_created": true,
					"fullscreen":     true,
					"hwnd":           123456,
				}, "")
			case "bad.method":
				raw := fmt.Sprintf(`{"id":%d,"error":{"code":"E_UNKNOWN_METHOD","message":"unknown method: bad.method"}}`+"\n", req.ID)
				_, _ = io.WriteString(outW, raw)
			}
		}
		p.finish(0)
	}()

	ctx := context.Background()
	client, _, err := StartControlClient(ctx, p, nil, nil)
	if err != nil {
		t.Fatalf("StartControlClient: %v", err)
	}
	defer func() {
		_ = p.Kill()
		<-client.Done()
	}()

	// Pre-subscription ring buffer + latch should capture window_gen 1 window_state + first_frame.
	sub, unsub := client.SubscribeEvents()
	defer unsub()
	gotFF := false
	for !gotFF {
		select {
		case ev := <-sub:
			if ev.Event == "display.first_frame" {
				if ev.WindowGen != 1 || ev.Width != 1920 || !ev.FullscreenPresented {
					t.Fatalf("unexpected pre-sub first_frame event: %+v", ev)
				}
				gotFF = true
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for pre-subscription display.first_frame")
		}
	}

	if ff, gen, ok := client.FirstFrameSnapshot(); !ok || gen != 1 || ff.Width != 1920 {
		t.Fatalf("FirstFrameSnapshot = (%+v, %d, %v), want gen=1 width=1920", ff, gen, ok)
	}

	// Emit window rebuild (window_gen 2) -> must invalidate gen 1 latch!
	_, _ = io.WriteString(outW, `{"event":"display.window_state","window_gen":2,"window_created":true,"fullscreen":true,"hwnd":123456}`+"\n")
	select {
	case ev := <-sub:
		if ev.Event != "display.window_state" || ev.WindowGen != 2 {
			t.Fatalf("unexpected window_state event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for display.window_state")
	}
	if _, gen, ok := client.FirstFrameSnapshot(); ok || gen != 2 {
		t.Fatalf("expected gen 1 latch invalidated after rebuild, got ok=%v gen=%d", ok, gen)
	}

	// Stale window_gen regression (gen 1 or 0 after gen 2) must be rejected.
	_, _ = io.WriteString(outW, `{"event":"display.first_frame","window_gen":1,"width":800,"height":600,"frame_count":9,"window_created":true,"fullscreen_presented":true}`+"\n")
	_, _ = io.WriteString(outW, `{"event":"display.first_frame","window_gen":0,"width":800,"height":600,"frame_count":9,"window_created":true,"fullscreen_presented":true}`+"\n")
	// Emit valid window_gen 2 first frame, then overflow ring with >64 hotkey events + unknown events.
	_, _ = io.WriteString(outW, `{"event":"display.first_frame","window_gen":2,"width":2560,"height":1440,"frame_count":1,"window_created":true,"fullscreen_presented":true}`+"\n")
	_, _ = io.WriteString(outW, `{"event":"unknown.noise","reason":"ignored"}`+"\n")
	for i := 0; i < maxControlEventRing+5; i++ {
		_, _ = io.WriteString(outW, `{"event":"input.hotkey","action":"native_exit_menu","hotkey":"Ctrl+Shift+F"}`+"\n")
	}
	// Allow reader goroutine to drain events, then verify authoritative latch survives ring eviction.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if ff, gen, ok := client.FirstFrameSnapshot(); ok && gen == 2 && ff.Width == 2560 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	snapCh, latch, snapGen, unsubSnap := client.SubscribeEventsWithSnapshot()
	defer unsubSnap()
	if latch == nil || snapGen != 2 || latch.Width != 2560 {
		t.Fatalf("SubscribeEventsWithSnapshot latch = (%+v, gen=%d), want gen=2 width=2560", latch, snapGen)
	}
	// Verify unknown.noise was filtered out of ring buffer and counted safely.
	for len(snapCh) > 0 {
		ev := <-snapCh
		if ev.Event == "unknown.noise" {
			t.Fatal("unknown event should have been ignored and not recorded in ring")
		}
	}
	if client.UnknownEventCount() < 1 {
		t.Fatalf("UnknownEventCount() = %d, want >= 1", client.UnknownEventCount())
	}

	// Capabilities parsed from hello
	if _, err := client.Hello(ctx); err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if !client.HasCapability("display.first_frame") || !client.HasCapability("input.hotkey") {
		t.Fatalf("missing expected hello capabilities: %v", client.Capabilities())
	}

	// Extended DisplayInfo fields parsed
	di, err := client.DisplayInfo(ctx)
	if err != nil || di.WindowGen != 2 || !di.WindowCreated || !di.Fullscreen || di.HWND != 123456 {
		t.Fatalf("DisplayInfo = %+v, err=%v", di, err)
	}

	// Structured RPC error preserves Code and Message
	err = client.Call(ctx, "bad.method", nil, nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "E_UNKNOWN_METHOD" {
		t.Fatalf("expected *RPCError with E_UNKNOWN_METHOD, got %T %v", err, err)
	}
}

func TestRequestGracefulShutdownSingleShotAndNoAutoKill(t *testing.T) {
	ctx := context.Background()
	proc := newFakeVMMProcess(4250, nil, fakeVMMBehavior{ignoreACPI: true})
	client, _, err := StartControlClient(ctx, proc, nil, nil)
	if err != nil {
		t.Fatalf("StartControlClient: %v", err)
	}
	defer func() {
		_ = client.ShutdownForce(ctx, time.Second)
	}()

	outcome, err := client.RequestGracefulShutdown(ctx, 50*time.Millisecond)
	if !errors.Is(err, driver.ErrGracefulShutdownTimeout) || outcome != GracefulSentAck {
		t.Fatalf("1st RequestGracefulShutdown = (%v, %v), want (SentAck, ErrGracefulShutdownTimeout)", outcome, err)
	}
	if client.isDone() {
		t.Fatal("RequestGracefulShutdown must NOT kill the VMM on ACPI timeout")
	}

	// Second call ("continue waiting") MUST NOT re-send ACPI.
	outcome2, err2 := client.RequestGracefulShutdown(ctx, 40*time.Millisecond)
	if !errors.Is(err2, driver.ErrGracefulShutdownTimeout) || outcome2 != GracefulSentAck {
		t.Fatalf("2nd RequestGracefulShutdown = (%v, %v), want (SentAck, ErrGracefulShutdownTimeout)", outcome2, err2)
	}
	proc.mu.Lock()
	gotShutdowns := append([]string(nil), proc.shutdowns...)
	proc.mu.Unlock()
	if !reflect.DeepEqual(gotShutdowns, []string{"acpi"}) {
		t.Fatalf("shutdown RPCs = %v, want single [acpi]", gotShutdowns)
	}
}

func TestDriverForceStopChecksSessionGenAndCapabilitiesNarrowing(t *testing.T) {
	dataRoot := t.TempDir()
	kernel, initrd, disk, _, _ := makeTestBootFiles(t)
	launcher := newFakeLauncher(fakeVMMBehavior{ignoreACPI: true})
	drv := Options{
		DataRoot:             func() string { return dataRoot },
		Launcher:             launcher,
		ACPIShutdownTimeout:  40 * time.Millisecond,
		ForceShutdownTimeout: time.Second,
	}.NewDriver()
	defer drv.Close()
	ctx := context.Background()

	// Create headless (no window) VM -> must NOT include CapNativeDisplay (and must be non-empty).
	if err := drv.Create(ctx, driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "headless-vm",
		Options:  map[string]any{"kernel": kernel, "initrd": initrd, "disk": disk, "window_enabled": false},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create headless-vm: %v", err)
	}
	headlessInfo, err := drv.Show(ctx, "headless-vm")
	if err != nil {
		t.Fatalf("Show headless-vm: %v", err)
	}
	if len(headlessInfo.Capabilities) == 0 || driver.HasCapability(headlessInfo.Capabilities, driver.CapNativeDisplay) {
		t.Fatalf("headless-vm capabilities = %v, want non-empty without native_display", headlessInfo.Capabilities)
	}

	// Create windowed VM -> MUST include CapNativeDisplay.
	if err := drv.Create(ctx, driver.CreateRequest{
		DriverID: drv.ID(),
		Name:     "gui-vm",
		Options:  map[string]any{"kernel": kernel, "initrd": initrd, "disk": disk, "window_enabled": true},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create gui-vm: %v", err)
	}
	guiInfo, err := drv.Show(ctx, "gui-vm")
	if err != nil {
		t.Fatalf("Show gui-vm: %v", err)
	}
	if !driver.HasCapability(guiInfo.Capabilities, driver.CapNativeDisplay) {
		t.Fatalf("gui-vm capabilities = %v, want native_display", guiInfo.Capabilities)
	}

	if _, err := drv.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv.ID(), "gui-vm")}); err != nil {
		t.Fatalf("Start gui-vm: %v", err)
	}
	state, err := drv.DisplayState(ctx, "gui-vm")
	if err != nil || state.SessionGen == 0 || state.DisplayPID == 0 {
		t.Fatalf("DisplayState = %+v, err=%v", state, err)
	}

	// RequestGracefulShutdown AND Stop(force=false) must time out cleanly without killing.
	if err := drv.Stop(ctx, "gui-vm", false, io.Discard, io.Discard); !errors.Is(err, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("Stop(force=false) err = %v, want ErrGracefulShutdownTimeout", err)
	}
	if err := drv.RequestGracefulShutdown(ctx, "gui-vm", 40*time.Millisecond); !errors.Is(err, driver.ErrGracefulShutdownTimeout) {
		t.Fatalf("RequestGracefulShutdown err = %v, want ErrGracefulShutdownTimeout", err)
	}

	// Zero AND wrong session generation must both be rejected!
	if err := drv.ForceStop(ctx, "gui-vm", 0); !errors.Is(err, driver.ErrSessionGenerationMismatch) {
		t.Fatalf("ForceStop(gen=0) err = %v, want ErrSessionGenerationMismatch", err)
	}
	if err := drv.ForceStop(ctx, "gui-vm", state.SessionGen+99); !errors.Is(err, driver.ErrSessionGenerationMismatch) {
		t.Fatalf("ForceStop wrong gen err = %v, want ErrSessionGenerationMismatch", err)
	}
	// Matching session generation succeeds!
	if err := drv.ForceStop(ctx, "gui-vm", state.SessionGen); err != nil {
		t.Fatalf("ForceStop matching gen err = %v", err)
	}
}

func TestShutdownGracefulDoesNotEscalateOnCancelAndReadyPIDCannotSpoof(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	p := &fakeVMMProcess{
		stdinR: inR, stdinW: inW,
		stdoutR: outR, stdoutW: outW,
		stderrR: errR, stderrW: errW,
		pid:    8881,
		exitCh: make(chan int, 1),
	}
	go func() {
		// Emit spoofed ready.pid=99999 different from OS proc PID 8881.
		_, _ = io.WriteString(outW, `{"event":"ready","protocol":1,"pid":99999}`+"\n")
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
		}
		p.finish(0)
	}()

	client, _, err := StartControlClient(context.Background(), p, nil, nil)
	if err != nil {
		t.Fatalf("StartControlClient: %v", err)
	}
	defer func() {
		_ = p.Kill()
		<-client.Done()
	}()
	if client.PID() != 8881 {
		t.Fatalf("client.PID() = %d, want OS PID 8881 (must not be overwritten by ready.pid)", client.PID())
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.ShutdownGraceful(canceledCtx, 50*time.Millisecond, 50*time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("ShutdownGraceful(canceled) = %v, want context.Canceled (must not auto-force)", err)
	}
	if client.isDone() {
		t.Fatal("canceled ShutdownGraceful must NOT kill the VMM")
	}
}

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

func TestDriverForceStopRejectsSessionGenAcrossRestart(t *testing.T) {
	dataRoot := t.TempDir()
	kernel, initrd, disk, _, _ := makeTestBootFiles(t)
	ctx := context.Background()

	drv1 := Options{
		DataRoot:             func() string { return dataRoot },
		Launcher:             newFakeLauncher(fakeVMMBehavior{ignoreACPI: true}),
		ForceShutdownTimeout: time.Second,
	}.NewDriver()
	if err := drv1.Create(ctx, driver.CreateRequest{
		DriverID: drv1.ID(),
		Name:     "restart-vm",
		Options:  map[string]any{"kernel": kernel, "initrd": initrd, "disk": disk, "window_enabled": true},
	}, io.Discard, io.Discard); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := drv1.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv1.ID(), "restart-vm")}); err != nil {
		t.Fatalf("drv1.Start: %v", err)
	}
	st1, err := drv1.DisplayState(ctx, "restart-vm")
	if err != nil || st1.SessionGen == 0 {
		t.Fatalf("drv1.DisplayState = (%+v, %v)", st1, err)
	}
	drv1.Close()

	// Simulate Sidecar restart with a brand new Driver instance.
	drv2 := Options{
		DataRoot:             func() string { return dataRoot },
		Launcher:             newFakeLauncher(fakeVMMBehavior{ignoreACPI: true}),
		ForceShutdownTimeout: time.Second,
	}.NewDriver()
	defer drv2.Close()
	if _, err := drv2.Start(ctx, driver.StartRequest{Ref: driver.NewVMRef(drv2.ID(), "restart-vm")}); err != nil {
		t.Fatalf("drv2.Start: %v", err)
	}
	st2, err := drv2.DisplayState(ctx, "restart-vm")
	if err != nil || st2.SessionGen == 0 {
		t.Fatalf("drv2.DisplayState = (%+v, %v)", st2, err)
	}
	if st1.SessionGen == st2.SessionGen {
		t.Fatalf("SessionGen collided across Driver restart: %d", st1.SessionGen)
	}
	if err := drv2.ForceStop(ctx, "restart-vm", st1.SessionGen); !errors.Is(err, driver.ErrSessionGenerationMismatch) {
		t.Fatalf("ForceStop with pre-restart SessionGen = %v, want ErrSessionGenerationMismatch", err)
	}
}
