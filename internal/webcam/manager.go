package webcam

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

type vmBridge struct {
	vmKey    string
	vmDir    string
	deviceID string
	listener net.Listener
	cancel   context.CancelFunc
	done     chan struct{}
	stats    *SessionStats

	mu      sync.Mutex
	lastErr string
}

// Manager supervises per-VM UVC Bulk webcam bridges and QMP usb-redir hot-plug.
type Manager struct {
	logf func(vmKey, line string)

	mu      sync.Mutex
	bridges map[string]*vmBridge
}

// NewManager creates a webcam bridge manager. logf may be nil.
func NewManager(logf func(vmKey, line string)) *Manager {
	return &Manager{
		logf:    logf,
		bridges: make(map[string]*vmBridge),
	}
}

// Supported reports whether native webcam capture is available on this OS.
func (m *Manager) Supported() bool { return platformSupported() }

// ListCameras enumerates host video capture devices.
func (m *Manager) ListCameras() ([]CameraDevice, error) {
	if !platformSupported() {
		return nil, nil
	}
	return listPlatformCameras()
}

// Status returns the current runtime state for vmKey.
func (m *Manager) Status(vmKey string) Status {
	m.mu.Lock()
	b := m.bridges[vmKey]
	m.mu.Unlock()
	if b == nil {
		return Status{}
	}
	b.mu.Lock()
	lastErr := b.lastErr
	b.mu.Unlock()
	return Status{
		Attached:  true,
		Streaming: b.stats.Streaming.Load(),
		DeviceID:  b.deviceID,
		LastError: lastErr,
	}
}

// Attach starts a local loopback usbredir server for vmKey and hot-plugs it
// into the running VM via QMP. It is idempotent when already attached with the
// same deviceID.
func (m *Manager) Attach(ctx context.Context, vmKey, vmDir, deviceID string) error {
	if !platformSupported() {
		return errors.ErrUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if existing := m.bridges[vmKey]; existing != nil {
		if existing.deviceID == deviceID && existing.vmDir == vmDir {
			m.mu.Unlock()
			return nil
		}
		delete(m.bridges, vmKey)
		m.mu.Unlock()
		m.teardownBridge(ctx, existing, true)
	} else {
		m.mu.Unlock()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen webcam bridge: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	bCtx, cancel := context.WithCancel(context.Background())
	b := &vmBridge{
		vmKey:    vmKey,
		vmDir:    vmDir,
		deviceID: deviceID,
		listener: ln,
		cancel:   cancel,
		done:     make(chan struct{}),
		stats:    &SessionStats{},
	}
	go m.serveBridge(bCtx, b)

	if err := m.attachQMP(ctx, vmDir, port); err != nil {
		cancel()
		_ = ln.Close()
		<-b.done
		return err
	}

	m.mu.Lock()
	prev := m.bridges[vmKey]
	m.bridges[vmKey] = b
	m.mu.Unlock()
	if prev != nil {
		m.teardownBridge(ctx, prev, false)
	}
	m.emit(vmKey, fmt.Sprintf("webcam: attached UVC Bulk device (port %d)", port))
	return nil
}

// Detach unplugs the usb-redir device from QEMU (best-effort) and stops the
// local bridge, guaranteeing the physical camera stream and LED are off.
func (m *Manager) Detach(ctx context.Context, vmKey, vmDir string) error {
	m.mu.Lock()
	b := m.bridges[vmKey]
	delete(m.bridges, vmKey)
	m.mu.Unlock()
	if b != nil {
		if b.vmDir == "" {
			b.vmDir = vmDir
		}
		m.teardownBridge(ctx, b, true)
		return nil
	}
	if vmDir != "" {
		return detachQMPBestEffort(ctx, vmDir)
	}
	return nil
}

// StopLocal tears down the local listener and camera stream without dialing QMP
// (used when a VM has already stopped, exited, or been deleted).
func (m *Manager) StopLocal(vmKey string) {
	m.mu.Lock()
	b := m.bridges[vmKey]
	delete(m.bridges, vmKey)
	m.mu.Unlock()
	if b != nil {
		m.teardownBridge(context.Background(), b, false)
	}
}

// CloseAll stops all active bridges without dialing QMP.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	list := make([]*vmBridge, 0, len(m.bridges))
	for k, b := range m.bridges {
		list = append(list, b)
		delete(m.bridges, k)
	}
	m.mu.Unlock()
	for _, b := range list {
		m.teardownBridge(context.Background(), b, false)
	}
}

func (m *Manager) serveBridge(ctx context.Context, b *vmBridge) {
	defer close(b.done)
	var sessionCancel context.CancelFunc
	var sessionDone chan struct{}
	stopSession := func() {
		if sessionCancel != nil {
			sessionCancel()
			<-sessionDone
			sessionCancel = nil
			sessionDone = nil
		}
	}
	defer stopSession()

	for {
		conn, err := b.listener.Accept()
		if err != nil {
			return
		}
		stopSession()
		sCtx, sCancel := context.WithCancel(ctx)
		sDone := make(chan struct{})
		sessionCancel = sCancel
		sessionDone = sDone
		source := newPlatformFrameSource(b.deviceID, func(format string, args ...any) {
			m.emit(b.vmKey, fmt.Sprintf(format, args...))
		})
		sess := NewRedirSession(conn, source, b.stats, func(format string, args ...any) {
			m.emit(b.vmKey, fmt.Sprintf(format, args...))
		})
		go func() {
			defer close(sDone)
			if runErr := sess.Run(sCtx); runErr != nil && sCtx.Err() == nil {
				b.mu.Lock()
				b.lastErr = runErr.Error()
				b.mu.Unlock()
				m.emit(b.vmKey, "webcam: session ended: "+runErr.Error())
			}
		}()
	}
}

func (m *Manager) teardownBridge(ctx context.Context, b *vmBridge, unplugQMP bool) {
	if unplugQMP && b.vmDir != "" {
		if err := detachQMPBestEffort(ctx, b.vmDir); err != nil {
			m.emit(b.vmKey, "webcam: QMP detach warning: "+err.Error())
		}
	}
	b.cancel()
	_ = b.listener.Close()
	<-b.done
}

func (m *Manager) attachQMP(ctx context.Context, vmDir string, port int) error {
	sock := qmp.SocketPath(vmDir)
	deadline := time.Now().Add(8 * time.Second)
	var conn *qmp.Conn
	var err error
	for {
		dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		conn, err = qmp.Dial(dialCtx, "unix", sock)
		cancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("connect QMP for webcam: %w", err)
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	defer conn.Close()

	_ = conn.DetachUSBRedir(ctx, DefaultChardevID, DefaultDeviceID)
	err = conn.AttachUSBRedir(ctx, DefaultChardevID, DefaultDeviceID, "127.0.0.1", port, DefaultUSBBus)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "bus") {
		err = conn.AttachUSBRedir(ctx, DefaultChardevID, DefaultDeviceID, "127.0.0.1", port, "")
	}
	return err
}

func detachQMPBestEffort(ctx context.Context, vmDir string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	qmpCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := qmp.Dial(qmpCtx, "unix", qmp.SocketPath(vmDir))
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.DetachUSBRedir(qmpCtx, DefaultChardevID, DefaultDeviceID)
}

func (m *Manager) emit(vmKey, line string) {
	if m.logf != nil {
		m.logf(vmKey, line)
	}
}
