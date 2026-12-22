package qmp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeFastNATExecutor struct {
	calls          []string
	failOn         string
	failError      error
	failRemaining  int
}

func (f *fakeFastNATExecutor) Execute(cmd string, _ any) error {
	f.calls = append(f.calls, cmd)
	if cmd == f.failOn {
		if f.failRemaining == 0 {
			return f.failError
		}
		if f.failRemaining > 0 {
			f.failRemaining--
			if f.failRemaining == 0 {
				f.failOn = ""
			}
			return f.failError
		}
	}
	return nil
}

func TestAttachFastNATRollbackOnDeviceAddFailure(t *testing.T) {
	exec := &fakeFastNATExecutor{
		failOn:    "device_add",
		failError: errors.New("no PCI slots"),
	}
	err := AttachFastNAT(context.Background(), exec, FastNATSpec{
		NetdevID:   FastNATIDPrefix + "net0",
		DeviceID:   FastNATIDPrefix + "dev0",
		SocketPath: "/tmp/fastnat.sock",
		MAC:        "52:54:00:5a:88:02",
	})
	if err == nil {
		t.Fatal("expected error from device_add")
	}
	want := []string{"netdev_add", "device_add", "netdev_del"}
	if len(exec.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", exec.calls, want)
	}
	for i := range want {
		if exec.calls[i] != want[i] {
			t.Fatalf("call[%d] = %q, want %q", i, exec.calls[i], want[i])
		}
	}
}

func TestDetachFastNATIgnoresNotFound(t *testing.T) {
	exec := &fakeFastNATExecutor{
		failOn:    "netdev_del",
		failError: errors.New("Netdev 'reims_fastnat_net0' not found"),
	}
	if err := DetachFastNAT(context.Background(), exec, "reims_fastnat_net0", "reims_fastnat_dev0"); err != nil {
		t.Fatalf("expected not-found to be ignored, got %v", err)
	}
}

func TestDetachFastNATRetriesInUse(t *testing.T) {
	orig := fastNATDetachRetryInterval
	fastNATDetachRetryInterval = time.Millisecond
	t.Cleanup(func() { fastNATDetachRetryInterval = orig })

	exec := &fakeFastNATExecutor{
		failOn:        "netdev_del",
		failError:     errors.New("QMP netdev_del: GenericError: Device 'reims_fastnat_net0' is in use"),
		failRemaining: 2,
	}
	if err := DetachFastNAT(context.Background(), exec, "reims_fastnat_net0", "reims_fastnat_dev0"); err != nil {
		t.Fatalf("expected retry to succeed after in-use clears, got %v", err)
	}
	want := []string{"device_del", "netdev_del", "netdev_del", "netdev_del"}
	if len(exec.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", exec.calls, want)
	}
	for i := range want {
		if exec.calls[i] != want[i] {
			t.Fatalf("call[%d] = %q, want %q", i, exec.calls[i], want[i])
		}
	}
}

func TestControlSocketsIncludesFallback(t *testing.T) {
	longDir := t.TempDir() + "\\" + strings.Repeat("a", 100)
	cands := ControlSockets(longDir, "my-vm", t.TempDir())
	if len(cands) < 2 {
		t.Fatalf("ControlSockets returned %v, want at least 2 candidates", cands)
	}
}
