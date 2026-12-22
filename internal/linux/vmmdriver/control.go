package vmmdriver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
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

	defaultReadyTimeout         = 15 * time.Second
	defaultACPIShutdownTimeout  = 15 * time.Second
	defaultForceShutdownTimeout = 5 * time.Second
	maxControlLineBytes         = 1 << 20 // 1 MiB
)

// PortForward represents one dynamically assigned host-to-guest port forward
// reported by reims-vmm in its ready event or forward.list response.
type PortForward struct {
	Host      string `json:"host,omitempty"`
	HostPort  int    `json:"host_port"`
	GuestPort int    `json:"guest_port"`
	Proto     string `json:"proto,omitempty"`
}

// UnmarshalJSON parses both structured forward objects and compact strings
// such as "127.0.0.1:54321:22" or "127.0.0.1:54321->22".
func (pf *PortForward) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var spec string
		if err := json.Unmarshal(data, &spec); err != nil {
			return err
		}
		parsed, err := parseForwardSpec(spec)
		if err != nil {
			return err
		}
		*pf = parsed
		return nil
	}
	var obj struct {
		Host       string `json:"host"`
		Listen     string `json:"listen"`
		Bind       string `json:"bind"`
		HostPort   int    `json:"host_port"`
		LocalPort  int    `json:"local_port"`
		GuestPort  int    `json:"guest_port"`
		TargetPort int    `json:"target_port"`
		Guest      int    `json:"guest"`
		Proto      string `json:"proto"`
		Protocol   string `json:"protocol"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	host := strings.TrimSpace(obj.Host)
	hostPort := obj.HostPort
	if hostPort == 0 {
		hostPort = obj.LocalPort
	}
	if host != "" && hostPort == 0 {
		if h, pStr, err := net.SplitHostPort(host); err == nil {
			if p, err := strconv.Atoi(pStr); err == nil {
				host = h
				hostPort = p
			}
		}
	}
	if listen := strings.TrimSpace(firstNonEmpty(obj.Listen, obj.Bind)); listen != "" {
		if h, pStr, err := net.SplitHostPort(listen); err == nil {
			if host == "" {
				host = h
			}
			if hostPort == 0 {
				if p, err := strconv.Atoi(pStr); err == nil {
					hostPort = p
				}
			}
		} else if host == "" {
			host = listen
		}
	}
	guestPort := obj.GuestPort
	if guestPort == 0 {
		guestPort = obj.TargetPort
	}
	if guestPort == 0 {
		guestPort = obj.Guest
	}
	proto := strings.TrimSpace(firstNonEmpty(obj.Proto, obj.Protocol))
	if proto == "" {
		proto = "tcp"
	}
	if host == "" {
		host = "127.0.0.1"
	}
	*pf = PortForward{
		Host:      host,
		HostPort:  hostPort,
		GuestPort: guestPort,
		Proto:     proto,
	}
	return nil
}

func parseForwardSpec(spec string) (PortForward, error) {
	s := strings.TrimSpace(spec)
	if left, right, ok := strings.Cut(s, "->"); ok {
		h, pStr, err := net.SplitHostPort(strings.TrimSpace(left))
		if err != nil {
			return PortForward{}, fmt.Errorf("invalid port forward %q: %w", spec, err)
		}
		hp, err := strconv.Atoi(pStr)
		if err != nil {
			return PortForward{}, fmt.Errorf("invalid host port in %q: %w", spec, err)
		}
		gp, err := strconv.Atoi(strings.TrimSpace(right))
		if err != nil {
			return PortForward{}, fmt.Errorf("invalid guest port in %q: %w", spec, err)
		}
		return PortForward{Host: h, HostPort: hp, GuestPort: gp, Proto: "tcp"}, nil
	}
	lastColon := strings.LastIndex(s, ":")
	if lastColon <= 0 {
		return PortForward{}, fmt.Errorf("invalid port forward %q", spec)
	}
	gp, err := strconv.Atoi(strings.TrimSpace(s[lastColon+1:]))
	if err != nil {
		return PortForward{}, fmt.Errorf("invalid guest port in %q: %w", spec, err)
	}
	h, pStr, err := net.SplitHostPort(strings.TrimSpace(s[:lastColon]))
	if err != nil {
		return PortForward{}, fmt.Errorf("invalid host address in %q: %w", spec, err)
	}
	hp, err := strconv.Atoi(pStr)
	if err != nil {
		return PortForward{}, fmt.Errorf("invalid host port in %q: %w", spec, err)
	}
	return PortForward{Host: h, HostPort: hp, GuestPort: gp, Proto: "tcp"}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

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
	ID       uint64          `json:"id,omitempty"`
	Event    string          `json:"event,omitempty"`
	Protocol int             `json:"protocol,omitempty"`
	PID      int             `json:"pid,omitempty"`
	Forwards []PortForward   `json:"forwards,omitempty"`
	OK       *bool           `json:"ok,omitempty"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    json.RawMessage `json:"error,omitempty"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// ControlClient manages a Control Plane v1 JSON-lines session with a single
// running reims-vmm process.
type ControlClient struct {
	proc           Process
	writeMu        sync.Mutex
	nextID         atomic.Uint64
	mu             sync.Mutex
	pending        map[uint64]chan rpcResponse
	forwards       []PortForward
	pid            int
	ready          bool
	exited         bool
	exitStat       ExitStatus
	closed         bool
	pointerButtons uint8

	readyCh chan ReadyEvent
	doneCh  chan struct{}
	onExit  func(ExitStatus)
}

// StartControlClient attaches to proc's stdio pipes, starts the JSON-lines
// multiplexer and exit monitor, and waits for the Control Plane v1 ready event.
func StartControlClient(ctx context.Context, proc Process, onExit func(ExitStatus), stderrSink io.Writer) (*ControlClient, ReadyEvent, error) {
	c := &ControlClient{
		proc:    proc,
		pending: make(map[uint64]chan rpcResponse),
		pid:     proc.PID(),
		readyCh: make(chan ReadyEvent, 1),
		doneCh:  make(chan struct{}),
		onExit:  onExit,
	}

	go c.drainStderr(stderrSink)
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
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var env rpcEnvelope
		if err := json.Unmarshal([]byte(line), &env); err != nil {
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
				if ev.PID > 0 {
					c.pid = ev.PID
				}
				c.forwards = append([]PortForward(nil), ev.Forwards...)
				c.mu.Unlock()
				c.readyCh <- ev
			}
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
			return fmt.Errorf("reims-vmm rpc error: %s", msg)
		}
		var errObj struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(env.Error, &errObj) == nil && errObj.Message != "" {
			return fmt.Errorf("reims-vmm rpc error: %s", errObj.Message)
		}
		return fmt.Errorf("reims-vmm rpc error: %s", string(env.Error))
	}
	if env.OK != nil && !*env.OK {
		return errors.New("reims-vmm rpc returned ok=false")
	}
	return nil
}

func (c *ControlClient) failPending(err error) {
	c.mu.Lock()
	c.closed = true
	pending := c.pending
	c.pending = make(map[uint64]chan rpcResponse)
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- rpcResponse{err: err}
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
	close(c.doneCh)
	if c.onExit != nil {
		c.onExit(st)
	}
}

// Call executes one Control Plane v1 JSON-lines RPC request.
func (c *ControlClient) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	id := c.nextID.Add(1)
	respCh := make(chan rpcResponse, 1)

	c.mu.Lock()
	if c.closed || c.exited {
		c.mu.Unlock()
		return errors.New("reims-vmm control connection is closed")
	}
	c.pending[id] = respCh
	c.mu.Unlock()

	payload, err := json.Marshal(rpcRequest{ID: id, Method: method, Params: params})
	if err != nil {
		c.removePending(id)
		return err
	}
	payload = append(payload, '\n')

	writeDone := make(chan error, 1)
	go func() {
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		if c.isDone() {
			writeDone <- errors.New("reims-vmm control connection is closed")
			return
		}
		stdin := c.proc.Stdin()
		if stdin == nil {
			writeDone <- errors.New("reims-vmm stdin is closed")
			return
		}
		_, err := stdin.Write(payload)
		writeDone <- err
	}()
	select {
	case writeErr := <-writeDone:
		if writeErr != nil {
			c.removePending(id)
			return fmt.Errorf("write control request %s: %w", method, writeErr)
		}
	case <-ctx.Done():
		c.removePending(id)
		return ctx.Err()
	case <-c.doneCh:
		c.removePending(id)
		return errors.New("reims-vmm exited while writing control request")
	}

	select {
	case resp := <-respCh:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 && string(resp.result) != "null" {
			if err := json.Unmarshal(resp.result, out); err != nil {
				return fmt.Errorf("decode %s response: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.removePending(id)
		return ctx.Err()
	}
}

func (c *ControlClient) removePending(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// Hello performs the `hello` RPC handshake.
func (c *ControlClient) Hello(ctx context.Context) (map[string]any, error) {
	var res map[string]any
	err := c.Call(ctx, "hello", map[string]any{"protocol": ControlProtocolVersion}, &res)
	return res, err
}

// Status queries live VM status via the `status` RPC.
func (c *ControlClient) Status(ctx context.Context) (StatusResult, error) {
	var res StatusResult
	err := c.Call(ctx, "status", nil, &res)
	return res, err
}

// Shutdown sends a `shutdown` RPC with mode `"acpi"` or `"force"`.
func (c *ControlClient) Shutdown(ctx context.Context, mode string) error {
	if mode != "acpi" && mode != "force" {
		return fmt.Errorf("invalid shutdown mode %q", mode)
	}
	return c.Call(ctx, "shutdown", map[string]any{"mode": mode}, nil)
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

// ShutdownGraceful attempts an ACPI shutdown first and falls back to `force`
// (and finally process Kill) if the guest ignores the ACPI power button.
func (c *ControlClient) ShutdownGraceful(ctx context.Context, acpiTimeout, forceTimeout time.Duration) error {
	if acpiTimeout <= 0 {
		acpiTimeout = defaultACPIShutdownTimeout
	}
	if forceTimeout <= 0 {
		forceTimeout = defaultForceShutdownTimeout
	}
	if c.isDone() {
		return nil
	}

	acpiCtx, cancelACPI := context.WithTimeout(ctx, acpiTimeout)
	_ = c.Shutdown(acpiCtx, "acpi")
	cancelACPI()

	if c.waitDone(acpiTimeout) {
		return nil
	}
	return c.ShutdownForce(ctx, forceTimeout)
}

// ShutdownForce sends `shutdown {"mode":"force"}` and falls back to Kill if the
// process does not terminate within forceTimeout.
func (c *ControlClient) ShutdownForce(ctx context.Context, forceTimeout time.Duration) error {
	if forceTimeout <= 0 {
		forceTimeout = defaultForceShutdownTimeout
	}
	if c.isDone() {
		return nil
	}
	fCtx, cancel := context.WithTimeout(ctx, forceTimeout)
	_ = c.Shutdown(fCtx, "force")
	cancel()

	if c.waitDone(forceTimeout) {
		return nil
	}
	killErr := c.Kill()
	if !c.waitDone(forceTimeout) {
		if killErr != nil {
			return fmt.Errorf("force stop reims-vmm: kill failed (%v) and process did not exit within %s", killErr, forceTimeout)
		}
		return fmt.Errorf("force stop reims-vmm: process did not exit within %s after kill", forceTimeout)
	}
	return nil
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
		guestPort = defaultSSHPort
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
