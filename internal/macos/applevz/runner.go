//go:build darwin

package applevz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// RunnerFile identifies the installed helper without launching it.
func RunnerFile() os.FileInfo {
	path, err := New(Options{}).runnerPath()
	if err != nil {
		return nil
	}
	info, _ := os.Stat(path)
	return info
}

const runnerName = "nivfold"

func (d *Driver) runnerPath() (string, error) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return "", errors.New("Apple virtualization requires Apple silicon macOS")
	}
	path := d.opts.RunnerPath
	if path == "" {
		executable, err := os.Executable()
		if err != nil {
			return "", err
		}
		path = filepath.Join(filepath.Dir(executable), runnerName)
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("the Apple virtualization helper path must be absolute")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("find Apple virtualization helper %q: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("the Apple virtualization helper is not executable: %q", path)
	}
	return path, nil
}

// Verify integrity before every execution, including control and restore
// commands that do not otherwise run a full protocol probe. Ad-hoc signatures
// do not identify a publisher. The installation directory must still be trusted.
func (d *Driver) verifiedRunner(ctx context.Context) (string, error) {
	path, err := d.runnerPath()
	if err != nil {
		return "", err
	}
	verify := d.opts.verify
	if verify == nil {
		verify = verifySignature
	}
	if err := verify(ctx, path); err != nil {
		return "", fmt.Errorf("verify Nivfold signature (reinstall a trusted signed build): %w", err)
	}
	return path, nil
}

type resourceBounds struct {
	PreferredCPUs int    `json:"recommended_cpu_count"`
	PreferredRAM  uint64 `json:"recommended_memory_mib"`
	MinCPU        int    `json:"minimum_cpu_count"`
	MaxCPU        int    `json:"maximum_cpu_count"`
	MinRAM        uint64 `json:"minimum_memory_mib"`
	MaxRAM        uint64 `json:"maximum_memory_mib"`
}

type runnerProbe struct {
	Runtime                 string         `json:"runtime"`
	Version                 int            `json:"protocol_version"`
	Supported               bool           `json:"supported"`
	Entitled                *bool          `json:"entitled"`
	VirtualizationSupported *bool          `json:"virtualization_supported"`
	Resources               resourceBounds `json:"resources"`
	Capabilities            []string       `json:"capabilities"`
}

// Probe checks both local platform support and the runner's protocol version.
func (d *Driver) Probe(ctx context.Context) error {
	_, err := d.runProbe(ctx)
	return err
}

func (d *Driver) probe(ctx context.Context) (resourceBounds, error) {
	probe, err := d.runProbe(ctx)
	return probe.Resources, err
}

func (d *Driver) runProbe(ctx context.Context) (runnerProbe, error) {
	var empty runnerProbe
	path, err := d.verifiedRunner(ctx)
	if err != nil {
		return empty, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "probe")
	var stdout, stderr outputTail
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return empty, fmt.Errorf("check Nivfold: %w", commandError(ctx, err, &stderr))
	}
	return decodeProbe(stdout.Bytes())
}

func decodeProbe(raw []byte) (runnerProbe, error) {
	var empty, probe runnerProbe
	if err := json.Unmarshal(raw, &probe); err != nil || probe.Runtime != runnerName || probe.Version != 1 {
		return empty, errors.New("expected a compatible Nivfold runtime (protocol 1)")
	}
	// Older protocol 1 runners only expose the aggregate supported bit.
	if probe.Entitled != nil && !*probe.Entitled {
		return empty, fmt.Errorf("Nivfold needs the virtualization entitlement: %w", os.ErrPermission)
	}
	if !probe.Supported || probe.VirtualizationSupported != nil && !*probe.VirtualizationSupported {
		return empty, errors.New("Nivfold reports this Mac is unsupported")
	}
	b := probe.Resources
	if b.MinCPU < 1 || b.MaxCPU < b.MinCPU || b.MinRAM < 1 || b.MaxRAM < b.MinRAM {
		return empty, errors.New("Nivfold did not report valid CPU and memory limits")
	}
	b.MinCPU, b.MaxCPU = max(b.MinCPU, minCPUs), min(b.MaxCPU, maxCPUs)
	b.MinRAM, b.MaxRAM = max(b.MinRAM, minMemoryMiB), min(b.MaxRAM, maxMemoryMiB)
	if b.MinCPU > b.MaxCPU || b.MinRAM > b.MaxRAM {
		return empty, errors.New("Nivfold resource limits cannot satisfy macOS guest requirements")
	}
	probe.Resources = b
	return probe, nil
}

func (d *Driver) invoke(ctx context.Context, vm instance, stdout, stderr io.Writer, action string, tail ...string) error {
	path, err := d.verifiedRunner(ctx)
	if err != nil {
		return err
	}
	args := append([]string{action, "--vm-dir", vm.dir}, tail...)
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = 2 * time.Second
	if action == "install" {
		cmd.WaitDelay = 15 * time.Second
		cmd.Cancel = func() error { return signalInstallOwner(vm, cmd.Process) }
	}
	log, err := openRegular(vm.path(logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return err
	}
	defer log.Close()
	var diagnostics outputTail
	cmd.Stdout = io.MultiWriter(log, orDiscard(stdout))
	// A caller may provide the same writer twice (the GUI does). Go may copy
	// stdout and stderr concurrently; route through one Go writer in that case
	// by always serializing writes through a shared mutex-bearing writer.
	cmd.Stderr = io.MultiWriter(log, &diagnostics, orDiscard(stderr))
	cmd.Stdout, cmd.Stderr = serializedWriters(cmd.Stdout, cmd.Stderr)
	if err := cmd.Run(); err != nil {
		if action == "install" && ctx.Err() != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 {
				// Cleanup or a non-cancellation error must not look like a clean cancellation.
				return commandError(context.WithoutCancel(ctx), err, &diagnostics)
			}
		}
		return commandError(ctx, err, &diagnostics)
	}
	return nil
}

func signalInstallOwner(vm instance, process *os.Process) error {
	// Installing is published only after the runner's signal handler is armed.
	// Wait briefly for it so early cancellation can use the same cleanup path.
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if status, err := vm.activeStatus(); err == nil && status.State == "installing" && status.PID == process.Pid {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return interruptInstaller(process)
}

func (d *Driver) control(ctx context.Context, name, action string, force bool, stdout, stderr io.Writer) error {
	vm, err := d.find(name)
	if err != nil {
		return err
	}
	var flags []string
	timeout := 5 * time.Second
	if action == "stop" {
		timeout = 70 * time.Second
		if force {
			timeout = 20 * time.Second
			flags = append(flags, "--force")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return d.invoke(ctx, vm, stdout, stderr, action, flags...)
}

func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	if req.Ref.DriverID != "" && req.Ref.DriverID != ID {
		return driver.StartResult{}, fmt.Errorf("incorrect driver %q", req.Ref.DriverID)
	}
	if vmstart.Headless(ctx) {
		return driver.StartResult{}, errors.New("headless mode is not supported by the Apple Virtualization driver")
	}
	if err := startIntents(req); err != nil {
		return driver.StartResult{}, err
	}
	bounds, err := d.probe(ctx)
	if err != nil {
		return driver.StartResult{}, err
	}
	return driver.StartResult{}, d.start(ctx, req.Ref.Name, bounds)
}

func startIntents(req driver.StartRequest) error {
	for _, intent := range req.Intents {
		if intent.BlockReason != "" {
			return errors.New(intent.BlockReason)
		}
		if len(intent.Args)+len(intent.Env)+len(intent.ClearKeys)+len(intent.PostStart) != 0 {
			return fmt.Errorf("plugin %q requested startup changes unsupported by Apple virtualization", intent.PluginID)
		}
		for _, warning := range intent.Warnings {
			if _, err := fmt.Fprintln(orDiscard(req.Stderr), warning); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Driver) start(ctx context.Context, name string, bounds resourceBounds) error {
	root, err := d.root(false)
	if err != nil {
		return err
	}
	op, err := lockOperations(root, name)
	if err != nil {
		return err
	}
	defer op.Close()
	vm, err := ownedInstance(root, name)
	if err != nil {
		return err
	}
	cfg, err := vm.config()
	if err != nil {
		return err
	}
	if err := vm.installed(); err != nil {
		return err
	}
	bounds, err = vm.applyGuestMinimum(bounds)
	if err != nil {
		return err
	}
	if err := bounds.validate(cfg); err != nil {
		return err
	}
	// The native owner takes the runtime lock. Probing it here would race
	// read-only status requests and would not reserve it for this launch.
	return d.launch(ctx, vm)
}

func (d *Driver) launch(ctx context.Context, vm instance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := d.verifiedRunner(ctx)
	if err != nil {
		return err
	}
	log, err := openRegular(vm.path(logFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return err
	}
	defer log.Close()
	// The native runner, VM and viewer outlive this command and the desktop.
	// File-backed output avoids blocking on a pipe or app writer after return.
	cmd := exec.Command(path, "run", "--vm-dir", vm.dir)
	cmd.Stdout, cmd.Stderr = log, log
	detachRunner(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := waitForStart(ctx, vm, cmd.Process.Pid, exited); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			err = errors.Join(err, d.cancelStart(vm, cmd.Process.Pid, exited))
		}
		return fmt.Errorf("start VM %q (see the VM logs): %w", vm.name, err)
	}
	return nil
}

func waitForStart(ctx context.Context, vm instance, pid int, exited <-chan error) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var lastStatusErr error
	for {
		select {
		case err := <-exited:
			if err == nil {
				err = errors.New("runner exited before the VM started")
			}
			return errors.Join(err, lastStatusErr)
		case <-ctx.Done():
			return errors.Join(ctx.Err(), lastStatusErr)
		case <-ticker.C:
			status, err := vm.status()
			if err != nil {
				// A status check can race with the runner publishing its state.
				lastStatusErr = fmt.Errorf("last startup status check: %w", err)
				continue
			}
			if status.PID == pid && status.State == "running" {
				return nil
			}
		}
	}
}

func (d *Driver) cancelStart(vm instance, pid int, exited <-chan error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 21*time.Second)
	defer cancel()
	// At cancellation the spawned helper may not have published a PID yet.
	// Wait briefly, but never send a stop command for an unrelated owner.
	for i := 0; i < 10; i++ {
		status, err := vm.status()
		if err != nil {
			return fmt.Errorf("cannot confirm VM state after cancellation: %w", err)
		}
		if status.PID == pid {
			err = d.invoke(ctx, vm, nil, nil, "stop", "--force", "--expect-pid", strconv.Itoa(pid))
			if err == nil {
				return nil
			}
			// The runner publishes its starting state before opening its socket.
			if i == 9 || ctx.Err() != nil {
				return fmt.Errorf("could not cancel the native startup; check VM state: %w", err)
			}
		} else if status.PID > 0 {
			return nil
		}
		select {
		case <-exited:
			return nil
		case <-time.After(100 * time.Millisecond):
		}
	}
	return errors.New("cannot confirm the startup owner; check VM state before retrying")
}

type serialWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (w serialWriter) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(data)
}

func serializedWriters(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	mu := new(sync.Mutex)
	return serialWriter{mu: mu, w: stdout}, serialWriter{mu: mu, w: stderr}
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

func commandError(ctx context.Context, err error, stderr *outputTail) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if detail := strings.TrimSpace(stderr.String()); detail != "" {
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}

// outputTail bounds short protocol responses and diagnostic output in memory.
type outputTail struct{ buf bytes.Buffer }

func (w *outputTail) Bytes() []byte  { return w.buf.Bytes() }
func (w *outputTail) String() string { return w.buf.String() }

func (w *outputTail) Write(b []byte) (int, error) {
	const limit = 8 << 10
	if len(b) >= limit {
		w.buf.Reset()
		_, err := w.buf.Write(b[len(b)-limit:])
		return len(b), err
	}
	if drop := w.buf.Len() + len(b) - limit; drop > 0 {
		// Release consumed space instead of keeping a buffer that grows with
		// consecutive writes.
		copy(w.Bytes(), w.Bytes()[drop:])
		w.buf.Truncate(w.buf.Len() - drop)
	}
	return w.buf.Write(b)
}
