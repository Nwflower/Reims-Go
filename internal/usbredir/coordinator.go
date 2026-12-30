package usbredir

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

var (
	// ErrVMSuspending is returned when Attach is requested while the target VM
	// is suspending or already detached for suspend.
	ErrVMSuspending = errors.New("usbredir: VM is suspending")
	// ErrStaleGeneration is returned when an async Attach's lifecycle generation
	// no longer matches the VM's current generation.
	ErrStaleGeneration = errors.New("usbredir: stale VM lifecycle generation")
	// ErrCoordinatorClosed is returned after Coordinator.CloseAll has been called.
	ErrCoordinatorClosed = errors.New("usbredir: coordinator is closed")
	// ErrInvalidSlot is returned when AttachRequest omits required identifiers.
	ErrInvalidSlot = errors.New("usbredir: vmKey, slotID, chardevID, and deviceID are required")
)

// AttachRequest describes a single usb-redir device slot to attach to a VM.
// Multiple independent features (e.g. generic USB passthrough and webcam L3
// plugins) can share one Coordinator per VM using distinct SlotID/ChardevID/DeviceID
// values while sharing the same per-VM suspend/detach lifecycle lock.
type AttachRequest struct {
	VMKey       string
	SlotID      string
	ChardevID   string
	DeviceID    string
	Bus         string
	QMPLocation qmp.SocketLocation
	// ExpectedPID is the live QEMU PID of the target VM. When <= 0, Coordinator
	// falls back to ReadQEMUPID(QMPLocation.Directory).
	ExpectedPID int
	// Fingerprint identifies the desired attachment target (e.g. host camera or
	// USB device ID) so repeated Attach calls with the same fingerprint are
	// idempotent.
	Fingerprint string
	CheckGen    bool
	ExpectedGen uint64
	// Serve runs the usb-redir session on the verified QEMU connection. It is
	// called in a background goroutine only after PeerVerifier confirms the peer
	// PID matches the target VM's QEMU process.
	Serve func(ctx context.Context, conn net.Conn) error
}

// SlotStatus reports the live state of one attached usb-redir slot.
type SlotStatus struct {
	Attached    bool
	Fingerprint string
	Port        int
	LastError   string
}

// QMPClient is the minimal QMP interface used by Coordinator, satisfied by
// *qmp.Conn and mock implementations in tests.
type QMPClient interface {
	AttachUSBRedir(ctx context.Context, chardevID, deviceID, host string, port int, bus string) error
	DetachUSBRedir(ctx context.Context, chardevID, deviceID string) error
	Close() error
}

type activeSlot struct {
	slotID      string
	chardevID   string
	deviceID    string
	fingerprint string
	qmpLoc      qmp.SocketLocation
	port        int
	listener    net.Listener
	cancel      context.CancelFunc
	done        chan struct{}

	mu      sync.Mutex
	alive   bool
	lastErr string
}

type vmState struct {
	opSem chan struct{} // capacity-1 per-VM lifecycle lock (ctx-aware)

	mu              sync.Mutex
	gen             uint64
	suspending      bool
	inFlightCancels map[uint64]context.CancelFunc
	nextInFlightID  uint64
	slots           map[string]*activeSlot
}

func newVMState() *vmState {
	return &vmState{
		opSem:           make(chan struct{}, 1),
		inFlightCancels: make(map[uint64]context.CancelFunc),
		slots:           make(map[string]*activeSlot),
	}
}

func (v *vmState) acquireOp(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case v.opSem <- struct{}{}:
		return func() { <-v.opSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (v *vmState) registerInFlight(cancel context.CancelFunc) uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.nextInFlightID++
	id := v.nextInFlightID
	v.inFlightCancels[id] = cancel
	return id
}

func (v *vmState) unregisterInFlight(id uint64) {
	v.mu.Lock()
	delete(v.inFlightCancels, id)
	v.mu.Unlock()
}

func (v *vmState) cancelAllInFlightLocked() {
	for id, cancel := range v.inFlightCancels {
		cancel()
		delete(v.inFlightCancels, id)
	}
}

// Coordinator manages shared QMP usb-redir attachments, target VM peer-PID
// verification, and per-VM attach/switch/close/suspend lifecycle serialization.
type Coordinator struct {
	logf         func(vmKey, line string)
	dialQMP      func(ctx context.Context, loc qmp.SocketLocation) (QMPClient, error)
	peerVerifier PeerVerifier
	closing      atomic.Bool

	mu  sync.Mutex
	vms map[string]*vmState
}

// NewCoordinator constructs a Coordinator with default QMP dialing and OS
// loopback peer-PID verification. logf may be nil.
func NewCoordinator(logf func(vmKey, line string)) *Coordinator {
	return &Coordinator{
		logf: logf,
		dialQMP: func(ctx context.Context, loc qmp.SocketLocation) (QMPClient, error) {
			return qmp.DialLocation(ctx, loc)
		},
		peerVerifier: VerifyLoopbackPeerPID,
		vms:          make(map[string]*vmState),
	}
}

func (c *Coordinator) vmState(vmKey string) *vmState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.vms[vmKey]
	if st == nil {
		st = newVMState()
		c.vms[vmKey] = st
	}
	return st
}

// Generation returns the current lifecycle generation counter for vmKey.
func (c *Coordinator) Generation(vmKey string) uint64 {
	st := c.vmState(vmKey)
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.gen
}

// Status returns the current live status of slotID on vmKey.
func (c *Coordinator) Status(vmKey, slotID string) SlotStatus {
	c.mu.Lock()
	st := c.vms[vmKey]
	c.mu.Unlock()
	if st == nil {
		return SlotStatus{}
	}
	st.mu.Lock()
	slot := st.slots[slotID]
	st.mu.Unlock()
	if slot == nil {
		return SlotStatus{}
	}
	slot.mu.Lock()
	alive := slot.alive
	lastErr := slot.lastErr
	slot.mu.Unlock()
	return SlotStatus{
		Attached:    alive,
		Fingerprint: slot.fingerprint,
		Port:        slot.port,
		LastError:   lastErr,
	}
}

// Attach starts a loopback listener guarded by peer-PID verification, hot-plugs
// the usb-redir device into QEMU via QMP, and hands the verified connection to
// req.Serve. It is serialized per VM with DetachSlot and BeginSuspend.
func (c *Coordinator) Attach(ctx context.Context, req AttachRequest) error {
	if c.closing.Load() {
		return ErrCoordinatorClosed
	}
	if req.VMKey == "" || req.SlotID == "" || req.ChardevID == "" || req.DeviceID == "" {
		return ErrInvalidSlot
	}
	if ctx == nil {
		ctx = context.Background()
	}

	expectedPID := req.ExpectedPID
	if expectedPID <= 0 {
		pid, err := ReadQEMUPID(req.QMPLocation.Directory)
		if err != nil {
			return fmt.Errorf("resolve target VM PID: %w", err)
		}
		expectedPID = pid
	}

	st := c.vmState(req.VMKey)

	// Register an in-flight cancel handle BEFORE waiting on opSem so
	// BeginSuspend or StopLocal can interrupt a queued or dialing Attach.
	opCtx, opCancel := context.WithCancel(ctx)
	defer opCancel()
	inFlightID := st.registerInFlight(opCancel)
	defer st.unregisterInFlight(inFlightID)

	unlock, err := st.acquireOp(opCtx)
	if err != nil {
		return err
	}
	defer unlock()

	if c.closing.Load() {
		return ErrCoordinatorClosed
	}

	st.mu.Lock()
	if st.suspending {
		st.mu.Unlock()
		return ErrVMSuspending
	}
	if req.CheckGen && st.gen != req.ExpectedGen {
		st.mu.Unlock()
		return ErrStaleGeneration
	}
	if existing := st.slots[req.SlotID]; existing != nil {
		existing.mu.Lock()
		alive := existing.alive
		existing.mu.Unlock()
		if alive && existing.fingerprint == req.Fingerprint && existing.qmpLoc.Resolve() == req.QMPLocation.Resolve() {
			st.mu.Unlock()
			return nil
		}
		delete(st.slots, req.SlotID)
		st.mu.Unlock()
		if detachErr := c.teardownSlot(opCtx, req.VMKey, existing, true); detachErr != nil {
			return fmt.Errorf("detach previous slot %s before switch: %w", req.SlotID, detachErr)
		}
	} else {
		st.mu.Unlock()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen usbredir bridge: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port

	sessCtx, sessCancel := context.WithCancel(context.Background())
	slot := &activeSlot{
		slotID:      req.SlotID,
		chardevID:   req.ChardevID,
		deviceID:    req.DeviceID,
		fingerprint: req.Fingerprint,
		qmpLoc:      req.QMPLocation,
		port:        port,
		listener:    ln,
		cancel:      sessCancel,
		done:        make(chan struct{}),
		alive:       true,
	}

	go c.serveSlot(sessCtx, req.VMKey, slot, expectedPID, req.Serve)

	if err := c.attachQMP(opCtx, req, port); err != nil {
		sessCancel()
		_ = ln.Close()
		<-slot.done
		return err
	}

	st.mu.Lock()
	if c.closing.Load() || st.suspending || (req.CheckGen && st.gen != req.ExpectedGen) {
		st.mu.Unlock()
		rbCtx, rbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = c.teardownSlot(rbCtx, req.VMKey, slot, true)
		rbCancel()
		if st.suspending {
			return ErrVMSuspending
		}
		if c.closing.Load() {
			return ErrCoordinatorClosed
		}
		return ErrStaleGeneration
	}
	st.slots[req.SlotID] = slot
	st.mu.Unlock()
	c.emit(req.VMKey, fmt.Sprintf("usbredir[%s]: attached (port %d, peer PID %d)", req.SlotID, port, expectedPID))
	return nil
}

// DetachSlot unplugs slotID from QEMU (returning any verified QMP detach error)
// and stops its local loopback listener and session.
func (c *Coordinator) DetachSlot(ctx context.Context, vmKey, slotID, chardevID, deviceID string, qmpLoc qmp.SocketLocation) error {
	if ctx == nil {
		ctx = context.Background()
	}
	st := c.vmState(vmKey)
	st.mu.Lock()
	st.gen++
	st.cancelAllInFlightLocked()
	st.mu.Unlock()

	unlock, err := st.acquireOp(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	st.mu.Lock()
	slot := st.slots[slotID]
	delete(st.slots, slotID)
	st.mu.Unlock()

	if slot != nil {
		if slot.qmpLoc.Resolve() == "" {
			slot.qmpLoc = qmpLoc
		}
		return c.teardownSlot(ctx, vmKey, slot, true)
	}
	if chardevID != "" || deviceID != "" {
		return c.detachQMP(ctx, qmpLoc, chardevID, deviceID)
	}
	return nil
}

// BeginSuspend cancels any in-flight Attach calls for vmKey, blocks new Attach
// calls until the returned release func is invoked, and performs verified QMP
// detach on every active usb-redir slot. If any slot fails to detach cleanly in
// QEMU, BeginSuspend releases the suspending gate and returns the joined error
// so the caller can abort suspend.
func (c *Coordinator) BeginSuspend(ctx context.Context, vmKey string, qmpLoc qmp.SocketLocation) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	st := c.vmState(vmKey)

	st.mu.Lock()
	st.suspending = true
	st.gen++
	st.cancelAllInFlightLocked()
	st.mu.Unlock()

	releaseSuspend := func() {
		st.mu.Lock()
		st.suspending = false
		st.mu.Unlock()
	}

	unlock, err := st.acquireOp(ctx)
	if err != nil {
		releaseSuspend()
		return nil, err
	}

	st.mu.Lock()
	slots := make([]*activeSlot, 0, len(st.slots))
	for id, s := range st.slots {
		slots = append(slots, s)
		delete(st.slots, id)
	}
	st.mu.Unlock()

	var errs []error
	for _, slot := range slots {
		if slot.qmpLoc.Resolve() == "" {
			slot.qmpLoc = qmpLoc
		}
		if err := c.teardownSlot(ctx, vmKey, slot, true); err != nil {
			errs = append(errs, fmt.Errorf("slot %s: %w", slot.slotID, err))
		}
	}
	unlock()

	if len(errs) > 0 {
		releaseSuspend()
		return nil, errors.Join(errs...)
	}
	return releaseSuspend, nil
}

// StopLocal cancels any in-flight Attach calls and tears down all local
// listeners/sessions for vmKey without dialing QMP. It never blocks waiting on
// a slow QMP dial.
func (c *Coordinator) StopLocal(vmKey string) {
	c.mu.Lock()
	st := c.vms[vmKey]
	c.mu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	st.gen++
	st.cancelAllInFlightLocked()
	slots := make([]*activeSlot, 0, len(st.slots))
	for id, s := range st.slots {
		slots = append(slots, s)
		delete(st.slots, id)
	}
	st.mu.Unlock()

	for _, slot := range slots {
		_ = c.teardownSlot(context.Background(), vmKey, slot, false)
	}
}

// CloseAll tears down all VMs cleanly without dialing QMP.
func (c *Coordinator) CloseAll() {
	c.closing.Store(true)
	c.mu.Lock()
	keys := make([]string, 0, len(c.vms))
	for k := range c.vms {
		keys = append(keys, k)
	}
	c.mu.Unlock()
	for _, k := range keys {
		c.StopLocal(k)
	}
}

func (c *Coordinator) serveSlot(ctx context.Context, vmKey string, slot *activeSlot, expectedPID int, serve func(context.Context, net.Conn) error) {
	defer func() {
		slot.mu.Lock()
		slot.alive = false
		slot.mu.Unlock()
		close(slot.done)
	}()

	conn, err := AcceptVerifiedPeer(ctx, slot.listener, expectedPID, c.peerVerifier, func(remote net.Addr, rejectErr error) {
		c.emit(vmKey, fmt.Sprintf("usbredir[%s]: rejected unauthorized connection from %v: %v", slot.slotID, remote, rejectErr))
	})
	if err != nil {
		if ctx.Err() == nil {
			slot.mu.Lock()
			slot.lastErr = err.Error()
			slot.mu.Unlock()
		}
		return
	}
	defer conn.Close()

	if serve != nil {
		if runErr := serve(ctx, conn); runErr != nil && ctx.Err() == nil {
			slot.mu.Lock()
			slot.lastErr = runErr.Error()
			slot.mu.Unlock()
			c.emit(vmKey, fmt.Sprintf("usbredir[%s]: session ended: %v", slot.slotID, runErr))
		}
	}
}

func (c *Coordinator) teardownSlot(ctx context.Context, vmKey string, slot *activeSlot, unplugQMP bool) error {
	var detachErr error
	if unplugQMP {
		detachErr = c.detachQMP(ctx, slot.qmpLoc, slot.chardevID, slot.deviceID)
	}
	slot.cancel()
	_ = slot.listener.Close()
	<-slot.done
	return detachErr
}

func (c *Coordinator) attachQMP(ctx context.Context, req AttachRequest, port int) error {
	deadline := time.Now().Add(8 * time.Second)
	var conn QMPClient
	var err error
	for {
		dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		conn, err = c.dialQMP(dialCtx, req.QMPLocation)
		cancel()
		if err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return fmt.Errorf("connect QMP for usbredir[%s]: %w", req.SlotID, err)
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

	// Clean up any stale device with the same ID before attaching.
	_ = conn.DetachUSBRedir(ctx, req.ChardevID, req.DeviceID)
	err = conn.AttachUSBRedir(ctx, req.ChardevID, req.DeviceID, "127.0.0.1", port, req.Bus)
	if err != nil && req.Bus != "" && strings.Contains(strings.ToLower(err.Error()), "bus") {
		err = conn.AttachUSBRedir(ctx, req.ChardevID, req.DeviceID, "127.0.0.1", port, "")
	}
	return err
}

func (c *Coordinator) detachQMP(ctx context.Context, loc qmp.SocketLocation, chardevID, deviceID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	qmpCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := c.dialQMP(qmpCtx, loc)
	if err != nil {
		return fmt.Errorf("connect QMP for detach: %w", err)
	}
	defer conn.Close()
	return conn.DetachUSBRedir(qmpCtx, chardevID, deviceID)
}

func (c *Coordinator) emit(vmKey, line string) {
	if c.logf != nil {
		c.logf(vmKey, line)
	}
}
