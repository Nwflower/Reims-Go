package webcam

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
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

type logMsg struct {
	vmKey string
	line  string
}

// Manager supervises per-VM UVC Bulk webcam bridges and QMP usb-redir hot-plug.
type Manager struct {
	logf    func(vmKey, line string)
	logCh   chan logMsg
	closing atomic.Bool

	mu      sync.Mutex
	bridges map[string]*vmBridge
	vmLocks map[string]*sync.Mutex
	vmGen   map[string]uint64
}

// NewManager creates a webcam bridge manager. logf may be nil.
func NewManager(logf func(vmKey, line string)) *Manager {
	m := &Manager{
		logf:    logf,
		bridges: make(map[string]*vmBridge),
		vmLocks: make(map[string]*sync.Mutex),
		vmGen:   make(map[string]uint64),
	}
	if logf != nil {
		m.logCh = make(chan logMsg, 256)
		go func() {
			for msg := range m.logCh {
				m.logf(msg.vmKey, msg.line)
			}
		}()
	}
	return m
}

func (m *Manager) lockVM(vmKey string) func() {
	m.mu.Lock()
	vmu := m.vmLocks[vmKey]
	if vmu == nil {
		vmu = &sync.Mutex{}
		m.vmLocks[vmKey] = vmu
	}
	m.mu.Unlock()
	vmu.Lock()
	return vmu.Unlock
}

// Generation returns the current lifecycle generation counter for vmKey.
// Callers launching background Attach calls capture this before spawning so
// an intervening Detach or StopLocal cancels the stale attach.
func (m *Manager) Generation(vmKey string) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.vmGen[vmKey]
}

// MediaFoundationAvailable reports whether native webcam capture dependencies
// are present on the current host (false on Windows N without Media Feature Pack).
func MediaFoundationAvailable() bool { return platformSupported() }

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
	unlock := m.lockVM(vmKey)
	defer unlock()
	return m.attachLocked(ctx, vmKey, vmDir, deviceID, false, 0)
}

// AttachIfGeneration performs Attach only if vmKey's lifecycle generation still
// equals expectedGen (preventing stale background startup attaches after stop).
func (m *Manager) AttachIfGeneration(ctx context.Context, vmKey, vmDir, deviceID string, expectedGen uint64) error {
	unlock := m.lockVM(vmKey)
	defer unlock()
	return m.attachLocked(ctx, vmKey, vmDir, deviceID, true, expectedGen)
}

func (m *Manager) attachLocked(ctx context.Context, vmKey, vmDir, deviceID string, checkGen bool, expectedGen uint64) error {
	if !platformSupported() {
		return errors.ErrUnsupported
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m.closing.Load() {
		return nil
	}
	m.mu.Lock()
	if checkGen && m.vmGen[vmKey] != expectedGen {
		m.mu.Unlock()
		return nil
	}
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
	if m.closing.Load() || (checkGen && m.vmGen[vmKey] != expectedGen) {
		m.mu.Unlock()
		m.teardownBridge(ctx, b, true)
		return nil
	}
	m.bridges[vmKey] = b
	m.mu.Unlock()
	m.emit(vmKey, fmt.Sprintf("webcam: attached UVC Bulk device (port %d)", port))
	return nil
}

// Detach unplugs the usb-redir device from QEMU (best-effort) and stops the
// local bridge, guaranteeing the physical camera stream and LED are off.
func (m *Manager) Detach(ctx context.Context, vmKey, vmDir string) error {
	unlock := m.lockVM(vmKey)
	defer unlock()
	m.mu.Lock()
	m.vmGen[vmKey]++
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
	unlock := m.lockVM(vmKey)
	defer unlock()
	m.mu.Lock()
	m.vmGen[vmKey]++
	b := m.bridges[vmKey]
	delete(m.bridges, vmKey)
	m.mu.Unlock()
	if b != nil {
		m.teardownBridge(context.Background(), b, false)
	}
}

// CloseAll stops all active bridges without dialing QMP.
func (m *Manager) CloseAll() {
	m.closing.Store(true)
	m.mu.Lock()
	keySet := make(map[string]struct{}, len(m.bridges)+len(m.vmLocks))
	for k := range m.bridges {
		keySet[k] = struct{}{}
	}
	for k := range m.vmLocks {
		keySet[k] = struct{}{}
	}
	m.mu.Unlock()
	for k := range keySet {
		m.StopLocal(k)
	}
}

func (m *Manager) serveBridge(ctx context.Context, b *vmBridge) {
	defer close(b.done)
	// Single-accept: close the listening socket immediately after QEMU connects
	// so no unrelated local process can connect or displace the active session.
	conn, err := b.listener.Accept()
	_ = b.listener.Close()
	if err != nil {
		return
	}
	source := newPlatformFrameSource(b.deviceID, func(format string, args ...any) {
		m.emit(b.vmKey, fmt.Sprintf(format, args...))
	})
	sess := NewRedirSession(conn, source, b.stats, func(format string, args ...any) {
		m.emit(b.vmKey, fmt.Sprintf(format, args...))
	})
	if runErr := sess.Run(ctx); runErr != nil && ctx.Err() == nil {
		b.mu.Lock()
		b.lastErr = runErr.Error()
		b.mu.Unlock()
		m.emit(b.vmKey, "webcam: session ended: "+runErr.Error())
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
	if m.logCh == nil {
		return
	}
	select {
	case m.logCh <- logMsg{vmKey: vmKey, line: line}:
	default:
	}
}
