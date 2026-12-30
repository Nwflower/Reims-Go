package usbredir

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

type fakeQMPClient struct {
	attachFn func(ctx context.Context, chardevID, deviceID, host string, port int, bus string) error
	detachFn func(ctx context.Context, chardevID, deviceID string) error
}

func (f *fakeQMPClient) AttachUSBRedir(ctx context.Context, chardevID, deviceID, host string, port int, bus string) error {
	if f.attachFn != nil {
		return f.attachFn(ctx, chardevID, deviceID, host, port, bus)
	}
	return nil
}

func (f *fakeQMPClient) DetachUSBRedir(ctx context.Context, chardevID, deviceID string) error {
	if f.detachFn != nil {
		return f.detachFn(ctx, chardevID, deviceID)
	}
	return nil
}

func (f *fakeQMPClient) Close() error { return nil }

func newTestCoordinator(client QMPClient, verify PeerVerifier) *Coordinator {
	c := NewCoordinator(nil)
	c.dialQMP = func(context.Context, qmp.SocketLocation) (QMPClient, error) {
		return client, nil
	}
	if verify != nil {
		c.peerVerifier = verify
	}
	return c
}

func TestReadQEMUPID(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("12345\n"), 0o600); err != nil {
		t.Fatalf("write qemu.pid: %v", err)
	}
	pid, err := ReadQEMUPID(dir)
	if err != nil || pid != 12345 {
		t.Fatalf("ReadQEMUPID = (%d, %v), want (12345, nil)", pid, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "qemu.pid"), []byte("not-a-pid"), 0o600); err != nil {
		t.Fatalf("write invalid qemu.pid: %v", err)
	}
	if _, err := ReadQEMUPID(dir); err == nil {
		t.Fatal("expected error for invalid qemu.pid")
	}
}

func TestCoordinatorInFlightAttachCanceledByBeginSuspend(t *testing.T) {
	dialStarted := make(chan struct{})
	client := &fakeQMPClient{
		attachFn: func(ctx context.Context, _, _, _ string, _ int, _ string) error {
			close(dialStarted)
			<-ctx.Done()
			return ctx.Err()
		},
	}
	c := newTestCoordinator(client, func(net.Conn, int) error { return nil })

	attachDone := make(chan error, 1)
	go func() {
		attachDone <- c.Attach(context.Background(), AttachRequest{
			VMKey:       "macos:test",
			SlotID:      "webcam",
			ChardevID:   "reims-webcam-ch",
			DeviceID:    "reims-webcam",
			ExpectedPID: 9999,
			Fingerprint: "cam-1",
		})
	}()

	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight attach")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	release, err := c.BeginSuspend(ctx, "macos:test", qmp.SocketLocation{})
	if err != nil {
		t.Fatalf("BeginSuspend: %v", err)
	}

	select {
	case aErr := <-attachDone:
		if aErr == nil {
			t.Fatal("expected in-flight Attach to be canceled by BeginSuspend")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canceled Attach to return")
	}

	// New Attach while suspending must be rejected immediately.
	if err := c.Attach(context.Background(), AttachRequest{
		VMKey:       "macos:test",
		SlotID:      "webcam",
		ChardevID:   "reims-webcam-ch",
		DeviceID:    "reims-webcam",
		ExpectedPID: 9999,
		Fingerprint: "cam-1",
	}); !errors.Is(err, ErrVMSuspending) {
		t.Fatalf("Attach during suspend = %v, want ErrVMSuspending", err)
	}

	if st := c.Status("macos:test", "webcam"); st.Attached {
		t.Fatalf("expected slot not attached after suspend, got %+v", st)
	}
	release()
}

func TestCoordinatorBeginSuspendReturnsDetachError(t *testing.T) {
	detachErr := errors.New("chardev still present in QEMU after detach")
	var allowAttach atomic.Bool
	allowAttach.Store(true)

	client := &fakeQMPClient{
		detachFn: func(_ context.Context, _, _ string) error {
			if allowAttach.Load() {
				// Pre-attach stale cleanup succeeds.
				return nil
			}
			return detachErr
		},
	}
	c := newTestCoordinator(client, func(net.Conn, int) error { return nil })

	if err := c.Attach(context.Background(), AttachRequest{
		VMKey:       "macos:test",
		SlotID:      "webcam",
		ChardevID:   "reims-webcam-ch",
		DeviceID:    "reims-webcam",
		ExpectedPID: 9999,
		Fingerprint: "cam-1",
	}); err != nil {
		t.Fatalf("Attach: %v", err)
	}

	allowAttach.Store(false)
	release, err := c.BeginSuspend(context.Background(), "macos:test", qmp.SocketLocation{})
	if !errors.Is(err, detachErr) {
		t.Fatalf("BeginSuspend err = %v, want %v", err, detachErr)
	}
	if release != nil {
		t.Fatal("expected nil release func when BeginSuspend fails")
	}
}

func TestCoordinatorMultipleSlotsCoexistAndDetachTogetherOnSuspend(t *testing.T) {
	var mu sync.Mutex
	var detached []string
	var detachActive atomic.Bool

	client := &fakeQMPClient{
		detachFn: func(_ context.Context, chardevID, _ string) error {
			if detachActive.Load() {
				mu.Lock()
				detached = append(detached, chardevID)
				mu.Unlock()
			}
			return nil
		},
	}
	c := newTestCoordinator(client, func(net.Conn, int) error { return nil })

	for _, s := range []struct {
		slot, ch, dev, fp string
	}{
		{"webcam", "reims-webcam-ch", "reims-webcam", "cam-1"},
		{"usb-1", "reims-usb-1-ch", "reims-usb-1", "vid:pid"},
	} {
		if err := c.Attach(context.Background(), AttachRequest{
			VMKey:       "macos:shared",
			SlotID:      s.slot,
			ChardevID:   s.ch,
			DeviceID:    s.dev,
			ExpectedPID: 7777,
			Fingerprint: s.fp,
		}); err != nil {
			t.Fatalf("Attach %s: %v", s.slot, err)
		}
	}

	if !c.Status("macos:shared", "webcam").Attached || !c.Status("macos:shared", "usb-1").Attached {
		t.Fatal("expected both webcam and usb-1 slots attached simultaneously")
	}

	detachActive.Store(true)
	release, err := c.BeginSuspend(context.Background(), "macos:shared", qmp.SocketLocation{})
	if err != nil {
		t.Fatalf("BeginSuspend: %v", err)
	}
	defer release()

	mu.Lock()
	gotCount := len(detached)
	mu.Unlock()
	if gotCount != 2 {
		t.Fatalf("expected 2 slots detached on suspend, got %d (%v)", gotCount, detached)
	}
	if c.Status("macos:shared", "webcam").Attached || c.Status("macos:shared", "usb-1").Attached {
		t.Fatal("expected both slots detached after BeginSuspend")
	}
}

func TestCoordinatorStopLocalDoesNotBlockOnSlowQMPDial(t *testing.T) {
	dialStarted := make(chan struct{})
	c := NewCoordinator(nil)
	c.peerVerifier = func(net.Conn, int) error { return nil }
	c.dialQMP = func(ctx context.Context, _ qmp.SocketLocation) (QMPClient, error) {
		select {
		case <-dialStarted:
		default:
			close(dialStarted)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}

	attachDone := make(chan error, 1)
	go func() {
		attachDone <- c.Attach(context.Background(), AttachRequest{
			VMKey:       "macos:slow",
			SlotID:      "webcam",
			ChardevID:   "ch",
			DeviceID:    "dev",
			ExpectedPID: 1111,
		})
	}()

	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow QMP dial")
	}

	start := time.Now()
	c.StopLocal("macos:slow")
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("StopLocal blocked for %v, expected non-blocking cancel", elapsed)
	}

	select {
	case err := <-attachDone:
		if err == nil {
			t.Fatal("expected slow Attach to fail after StopLocal")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canceled slow Attach")
	}
}
