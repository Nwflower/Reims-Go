package vmmproto

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/executil"
)

const (
	// ControlProtocolVersion is the expected Control Plane v1 wire protocol version.
	ControlProtocolVersion = 1

	// ExitCodePoweroff indicates a clean guest poweroff.
	ExitCodePoweroff = 0
	// ExitCodeReboot indicates the guest requested a reboot.
	ExitCodeReboot = 10

	defaultACPIShutdownTimeout  = 15 * time.Second
	defaultForceShutdownTimeout = 5 * time.Second
	maxControlLineBytes         = 1 << 20 // 1 MiB
)

// ReadyEvent is the startup handshake event emitted on stdout by reims-vmm.
type ReadyEvent struct {
	Event    string        `json:"event"`
	Protocol int           `json:"protocol"`
	PID      int           `json:"pid"`
	Forwards []PortForward `json:"forwards,omitempty"`
}

// StatusResult is the payload returned by the control plane `status` RPC.
type StatusResult struct {
	State    string        `json:"state,omitempty"`
	PID      int           `json:"pid,omitempty"`
	CPUs     int           `json:"cpus,omitempty"`
	Forwards []PortForward `json:"forwards,omitempty"`
}

// ExitStatus classifies how a reims-vmm child process exited.
type ExitStatus struct {
	Code   int
	Reason string // "poweroff" | "reboot" | "error"
	Err    error
}

// ClassifyExitCode maps a reims-vmm process exit code to a lifecycle reason.
func ClassifyExitCode(code int, err error) ExitStatus {
	switch code {
	case ExitCodePoweroff:
		if err == nil {
			return ExitStatus{Code: 0, Reason: "poweroff"}
		}
		return ExitStatus{Code: 0, Reason: "error", Err: err}
	case ExitCodeReboot:
		return ExitStatus{Code: ExitCodeReboot, Reason: "reboot"}
	default:
		return ExitStatus{Code: code, Reason: "error", Err: err}
	}
}

// Process abstracts a running reims-vmm child process so unit tests can drive
// the full Control Plane v1 client over in-memory pipes without a real WHP VMM.
type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	PID() int
	Wait() (int, error)
	Kill() error
}

// Launcher spawns a reims-vmm child process.
type Launcher interface {
	Launch(ctx context.Context, exe string, args []string) (Process, error)
}

type execLauncher struct{}

// DefaultLauncher returns the production OS process launcher for reims-vmm.exe.
func DefaultLauncher() Launcher { return execLauncher{} }

type execProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func (execLauncher) Launch(ctx context.Context, exe string, args []string) (Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The VM outlives the Start() handshake context; Stop()/Close() manages lifetime.
	cmd := executil.CommandHidden(context.Background(), exe, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr}, nil
}

func (p *execProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *execProcess) Stderr() io.ReadCloser { return p.stderr }
func (p *execProcess) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}
func (p *execProcess) Wait() (int, error) {
	err := p.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), err
	}
	return -1, err
}
func (p *execProcess) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	return p.cmd.Process.Kill()
}

type rpcRequest struct {
	ID     uint64 `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type rpcEnvelope struct {
	ID       uint64        `json:"id,omitempty"`
	Protocol int           `json:"protocol,omitempty"`
	PID      int           `json:"pid,omitempty"`
	Forwards []PortForward `json:"forwards,omitempty"`
	ControlEvent
	OK     *bool           `json:"ok,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

const (
	writeJobQueued   int32 = 0
	writeJobWriting  int32 = 1
	writeJobCanceled int32 = 2
	writeQueueCap          = 32
)

type writeJob struct {
	id      uint64
	ctx     context.Context
	payload []byte
	state   atomic.Int32
	done    chan error
}

// ControlClient manages a Control Plane v1 JSON-lines session with a single
// running reims-vmm process.
type ControlClient struct {
	proc         Process
	nextID       atomic.Uint64
	mu           sync.Mutex
	pending      map[uint64]chan rpcResponse
	forwards     []PortForward
	capabilities []string
	pid          int
	ready        bool
	exited       bool
	exitStat     ExitStatus
	closed       bool

	events      controlEventBus
	acpiClaimed atomic.Bool
	acpiOutcome atomic.Uint32
	writeQueue  chan *writeJob
	closedCh    chan struct{}
	closeOnce   sync.Once

	readyCh    chan ReadyEvent
	stderrDone chan struct{}
	doneCh     chan struct{}
	onExit     func(ExitStatus)
}

// StartControlClient attaches to proc's stdio pipes, starts the JSON-lines
// multiplexer and exit monitor, and waits for the Control Plane v1 ready event.
func StartControlClient(ctx context.Context, proc Process, onExit func(ExitStatus), stderrSink io.Writer) (*ControlClient, ReadyEvent, error) {
	return StartControlClientWithDiagnostics(ctx, proc, onExit, stderrSink, nil)
}

// StartControlClientWithDiagnostics optionally reports unknown wire events.
// The host only needs their count and does not install a desktop logger.
func StartControlClientWithDiagnostics(ctx context.Context, proc Process, onExit func(ExitStatus), stderrSink io.Writer, onUnknown func(string)) (*ControlClient, ReadyEvent, error) {
	c := &ControlClient{
		events:     controlEventBus{onUnknown: onUnknown},
		proc:       proc,
		pending:    make(map[uint64]chan rpcResponse),
		pid:        proc.PID(),
		writeQueue: make(chan *writeJob, writeQueueCap),
		closedCh:   make(chan struct{}),
		readyCh:    make(chan ReadyEvent, 1),
		stderrDone: make(chan struct{}),
		doneCh:     make(chan struct{}),
		onExit:     onExit,
	}

	go c.drainStderr(stderrSink)
	go c.writeLoop()
	go c.readStdout()
	go c.monitorExit()

	const killWaitTimeout = 2 * time.Second
	select {
	case ev, ok := <-c.readyCh:
		if !ok {
			if !c.waitDone(killWaitTimeout) {
				_ = c.Kill()
				c.waitDone(killWaitTimeout)
			}
			st, _ := c.ExitStatus()
			return nil, ReadyEvent{}, fmt.Errorf("reims-vmm closed stdout before ready (code=%d, reason=%s): %v", st.Code, st.Reason, st.Err)
		}
		if ev.Protocol != ControlProtocolVersion {
			_ = c.Kill()
			c.waitDone(killWaitTimeout)
			return nil, ReadyEvent{}, fmt.Errorf("unsupported reims-vmm control protocol version %d (want %d)", ev.Protocol, ControlProtocolVersion)
		}
		return c, ev, nil
	case <-c.doneCh:
		st, _ := c.ExitStatus()
		return nil, ReadyEvent{}, fmt.Errorf("reims-vmm exited before ready (code=%d, reason=%s): %v", st.Code, st.Reason, st.Err)
	case <-ctx.Done():
		_ = c.Kill()
		c.waitDone(killWaitTimeout)
		return nil, ReadyEvent{}, fmt.Errorf("waiting for reims-vmm ready event: %w", ctx.Err())
	}
}

func (c *ControlClient) drainStderr(sink io.Writer) {
	defer close(c.stderrDone)
	r := c.proc.Stderr()
	if r == nil {
		return
	}
	defer r.Close()
	if sink == nil {
		_, _ = io.Copy(io.Discard, r)
		return
	}
	_, _ = io.Copy(sink, r)
}

func (c *ControlClient) readStdout() {
	r := c.proc.Stdout()
	if r == nil {
		close(c.readyCh)
		return
	}
	defer r.Close()
	defer func() {
		c.failPending(errors.New("reims-vmm control stream closed"))
		c.events.close()
		c.mu.Lock()
		alreadyReady := c.ready
		c.mu.Unlock()
		if !alreadyReady {
			close(c.readyCh)
		}
	}()

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxControlLineBytes)
	readySent := false
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		// Unmarshal copies RawMessage fields before Scan reuses line.
		var env rpcEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		if env.Event != "" && env.ID == 0 {
			if env.Event == "ready" && !readySent {
				readySent = true
				ev := ReadyEvent{
					Event:    env.Event,
					Protocol: env.Protocol,
					PID:      env.PID,
					Forwards: env.Forwards,
				}
				c.mu.Lock()
				c.ready = true
				// Never let an untrusted ready.pid overwrite a known OS-spawned PID.
				if c.pid <= 0 && ev.PID > 0 {
					c.pid = ev.PID
				}
				c.forwards = append([]PortForward(nil), ev.Forwards...)
				c.mu.Unlock()
				c.readyCh <- ev
				continue
			}
			c.events.record(env.ControlEvent)
			continue
		}
		if env.ID != 0 {
			c.dispatchResponse(env)
		}
	}
}

func (c *ControlClient) dispatchResponse(env rpcEnvelope) {
	c.mu.Lock()
	ch := c.pending[env.ID]
	delete(c.pending, env.ID)
	c.mu.Unlock()
	if ch == nil {
		return
	}
	if err := parseRPCError(env); err != nil {
		ch <- rpcResponse{err: err}
		return
	}
	ch <- rpcResponse{result: env.Result}
}

func parseRPCError(env rpcEnvelope) error {
	if len(env.Error) > 0 && string(env.Error) != "null" {
		var msg string
		if json.Unmarshal(env.Error, &msg) == nil && msg != "" {
			return &RPCError{Message: msg}
		}
		var errObj struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(env.Error, &errObj) == nil && (errObj.Message != "" || errObj.Code != nil) {
			code := ""
			if errObj.Code != nil {
				code = fmt.Sprint(errObj.Code)
			}
			return &RPCError{Code: code, Message: errObj.Message}
		}
		return &RPCError{Message: string(env.Error)}
	}
	if env.OK != nil && !*env.OK {
		return &RPCError{Message: "ok=false"}
	}
	return nil
}

func (c *ControlClient) failPending(err error) {
	c.mu.Lock()
	c.closed = true
	pending := c.pending
	c.pending = make(map[uint64]chan rpcResponse)
	c.mu.Unlock()
	c.closeOnce.Do(func() {
		close(c.closedCh)
		// Closing stdin unblocks any writeLoop stuck on a full pipe once the
		// control stream disconnects (even if the child process stays alive).
		if stdin := c.proc.Stdin(); stdin != nil {
			_ = stdin.Close()
		}
	})
	for _, ch := range pending {
		ch <- rpcResponse{err: err}
	}
}

func (c *ControlClient) isStreamClosed() bool {
	select {
	case <-c.closedCh:
		return true
	case <-c.doneCh:
		return true
	default:
		return false
	}
}

func (c *ControlClient) monitorExit() {
	code, err := c.proc.Wait()
	st := ClassifyExitCode(code, err)
	c.mu.Lock()
	c.exited = true
	c.exitStat = st
	c.mu.Unlock()
	c.failPending(fmt.Errorf("reims-vmm exited (code=%d, reason=%s)", st.Code, st.Reason))
	if c.proc.Stdin() != nil {
		_ = c.proc.Stdin().Close()
	}
	// Wait briefly for stderr draining to finish so onExit closes vmm.log cleanly
	// BEFORE doneCh is closed (prevents Windows sharing violation on os.RemoveAll).
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-c.stderrDone:
	case <-timer.C:
	}
	if c.onExit != nil {
		c.onExit(st)
	}
	close(c.doneCh)
}

func (c *ControlClient) writeLoop() {
	drainClosed := func() {
		for {
			select {
			case job := <-c.writeQueue:
				if job.state.CompareAndSwap(writeJobQueued, writeJobCanceled) {
					job.done <- errors.New("reims-vmm control connection is closed")
				}
			default:
				return
			}
		}
	}
	for {
		select {
		case <-c.closedCh:
			drainClosed()
			return
		case <-c.doneCh:
			drainClosed()
			return
		case job := <-c.writeQueue:
			if c.isStreamClosed() {
				if job.state.CompareAndSwap(writeJobQueued, writeJobCanceled) {
					job.done <- errors.New("reims-vmm control connection is closed")
				}
				drainClosed()
				return
			}
			if job.ctx != nil && job.ctx.Err() != nil {
				if job.state.CompareAndSwap(writeJobQueued, writeJobCanceled) {
					job.done <- job.ctx.Err()
				}
				continue
			}
			// Atomically arbitrate write authorization against caller cancellation.
			if !job.state.CompareAndSwap(writeJobQueued, writeJobWriting) {
				continue
			}
			stdin := c.proc.Stdin()
			if stdin == nil {
				job.done <- errors.New("reims-vmm stdin is closed")
				continue
			}
			_, err := stdin.Write(job.payload)
			job.done <- err
		}
	}
}

// tryCancelQueuedWrite attempts to cancel a queued write before writeLoop
// authorizes it and reports whether writeLoop had already entered writeJobWriting.
func tryCancelQueuedWrite(job *writeJob) (attempted bool) {
	job.state.CompareAndSwap(writeJobQueued, writeJobCanceled)
	return job.state.Load() == writeJobWriting
}

// Call executes one Control Plane v1 JSON-lines RPC request.
func (c *ControlClient) Call(ctx context.Context, method string, params any, out any) error {
	_, err := c.callTracked(ctx, method, params, out)
	return err
}

// callTracked executes an RPC over the single bounded writer and atomically
// reports whether the write was authorized to touch stdin (distinguishing
// guaranteed not_sent from indeterminate/sent).
func (c *ControlClient) callTracked(ctx context.Context, method string, params any, out any) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	id := c.nextID.Add(1)
	respCh := make(chan rpcResponse, 1)

	c.mu.Lock()
	if c.closed || c.exited {
		c.mu.Unlock()
		return false, errors.New("reims-vmm control connection is closed")
	}
	c.pending[id] = respCh
	c.mu.Unlock()

	payload, err := json.Marshal(rpcRequest{ID: id, Method: method, Params: params})
	if err != nil {
		c.removePending(id)
		return false, err
	}
	payload = append(payload, '\n')

	job := &writeJob{
		id:      id,
		ctx:     ctx,
		payload: payload,
		done:    make(chan error, 1),
	}
	select {
	case c.writeQueue <- job:
	case <-ctx.Done():
		c.removePending(id)
		return false, ctx.Err()
	case <-c.closedCh:
		c.removePending(id)
		return false, errors.New("reims-vmm control connection is closed")
	case <-c.doneCh:
		c.removePending(id)
		return false, errors.New("reims-vmm control connection is closed")
	}

	select {
	case writeErr := <-job.done:
		if writeErr != nil {
			c.removePending(id)
			return job.state.Load() == writeJobWriting, fmt.Errorf("write control request %s: %w", method, writeErr)
		}
	case <-ctx.Done():
		// Arbitrate cancellation BEFORE removing pending entry; only writeJobWriting
		// means the write was authorized (writeLoop may have already set writeJobCanceled).
		attempted := tryCancelQueuedWrite(job)
		c.removePending(id)
		return attempted, ctx.Err()
	case <-c.closedCh:
		attempted := tryCancelQueuedWrite(job)
		c.removePending(id)
		if !attempted {
			return false, errors.New("reims-vmm control connection closed while queueing request")
		}
		return true, errors.New("reims-vmm control connection closed while writing request")
	case <-c.doneCh:
		attempted := tryCancelQueuedWrite(job)
		c.removePending(id)
		if !attempted {
			return false, errors.New("reims-vmm exited while queueing control request")
		}
		return true, errors.New("reims-vmm exited while writing control request")
	}

	select {
	case resp := <-respCh:
		if resp.err != nil {
			return true, resp.err
		}
		if out != nil && len(resp.result) > 0 && string(resp.result) != "null" {
			if err := json.Unmarshal(resp.result, out); err != nil {
				return true, fmt.Errorf("decode %s response: %w", method, err)
			}
		}
		return true, nil
	case <-ctx.Done():
		c.removePending(id)
		return true, ctx.Err()
	case <-c.closedCh:
		c.removePending(id)
		return true, errors.New("reims-vmm control connection closed before replying to request")
	case <-c.doneCh:
		c.removePending(id)
		return true, errors.New("reims-vmm exited before replying to control request")
	}
}

func (c *ControlClient) removePending(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// Hello performs the `hello` RPC handshake and caches any advertised capabilities.
func (c *ControlClient) Hello(ctx context.Context) (map[string]any, error) {
	var res map[string]any
	err := c.Call(ctx, "hello", map[string]any{"protocol": ControlProtocolVersion}, &res)
	if err == nil && res != nil {
		if rawCaps, ok := res["capabilities"].([]any); ok {
			caps := make([]string, 0, len(rawCaps))
			for _, item := range rawCaps {
				if s, ok := item.(string); ok && s != "" {
					caps = append(caps, s)
				}
			}
			c.mu.Lock()
			c.capabilities = caps
			c.mu.Unlock()
		}
	}
	return res, err
}

// Status queries live VM status via the `status` RPC.
func (c *ControlClient) Status(ctx context.Context) (StatusResult, error) {
	var res StatusResult
	err := c.Call(ctx, "status", nil, &res)
	return res, err
}

// SerialWrite injects input bytes into the guest serial console via `serial.write`.
func (c *ControlClient) SerialWrite(ctx context.Context, data string) error {
	return c.Call(ctx, "serial.write", map[string]any{"data": data}, nil)
}

// ForwardList queries active port forwards via `forward.list` and updates cached forwards.
func (c *ControlClient) ForwardList(ctx context.Context) ([]PortForward, error) {
	var raw json.RawMessage
	if err := c.Call(ctx, "forward.list", nil, &raw); err != nil {
		return nil, err
	}
	var forwards []PortForward
	if err := json.Unmarshal(raw, &forwards); err != nil {
		var wrapped struct {
			Forwards []PortForward `json:"forwards"`
		}
		if wErr := json.Unmarshal(raw, &wrapped); wErr != nil {
			return nil, fmt.Errorf("decode forward.list response: %w", err)
		}
		forwards = wrapped.Forwards
	}
	c.mu.Lock()
	c.forwards = append([]PortForward(nil), forwards...)
	c.mu.Unlock()
	return forwards, nil
}

func (c *ControlClient) isDone() bool {
	select {
	case <-c.doneCh:
		return true
	default:
		return false
	}
}

func (c *ControlClient) waitDone(timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-c.doneCh:
		return true
	case <-timer.C:
		return false
	}
}

// Kill forcibly terminates the underlying child process.
func (c *ControlClient) Kill() error {
	return c.proc.Kill()
}

// Done returns a channel closed when the child process exits.
func (c *ControlClient) Done() <-chan struct{} { return c.doneCh }

// ExitStatus returns the exit classification once the process has exited.
func (c *ControlClient) ExitStatus() (ExitStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exitStat, c.exited
}

// PID returns the reims-vmm child process PID.
func (c *ControlClient) PID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pid
}

// Forwards returns a copy of the currently known port forwards.
func (c *ControlClient) Forwards() []PortForward {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]PortForward(nil), c.forwards...)
}

// AssignedSSHPort returns the dynamically assigned host port forwarding to guestPort.
func (c *ControlClient) AssignedSSHPort(guestPort int) int {
	if guestPort <= 0 {
		guestPort = DefaultSSHPort
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, fw := range c.forwards {
		if fw.GuestPort == guestPort && fw.HostPort > 0 {
			return fw.HostPort
		}
	}
	return 0
}
