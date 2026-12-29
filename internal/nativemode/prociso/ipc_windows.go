//go:build windows

package prociso

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"golang.org/x/sys/windows"
)

const (
	pipeAccessDuplex          = 0x00000003
	fileFlagFirstPipeInstance = 0x00080000
	fileFlagOverlapped        = 0x40000000
	pipeTypeByte              = 0x00000000
	pipeReadModeByte          = 0x00000000
	pipeWait                  = 0x00000000
	pipeRejectRemoteClient    = 0x00000008
	pipeMaxInstances          = 4
)

var (
	procCreateNamedPipeW            = kernel32ProcIso.NewProc("CreateNamedPipeW")
	procConnectNamedPipe            = kernel32ProcIso.NewProc("ConnectNamedPipe")
	procDisconnectNamedPipe         = kernel32ProcIso.NewProc("DisconnectNamedPipe")
	procGetNamedPipeClientProcessId = kernel32ProcIso.NewProc("GetNamedPipeClientProcessId")
	procGetNamedPipeServerProcessId = kernel32ProcIso.NewProc("GetNamedPipeServerProcessId")
)

func waitOverlapped(h windows.Handle, ov *windows.Overlapped, stopEv windows.Handle) (uint32, error) {
	handles := []windows.Handle{ov.HEvent, stopEv}
	ev, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
	if err != nil || ev == windows.WAIT_OBJECT_0+1 {
		// Stop event signaled: cancel this exact overlapped op and wait for it
		// to settle on the owning goroutine before closing h (zero handle race!).
		_ = windows.CancelIoEx(h, ov)
		var n uint32
		_ = windows.GetOverlappedResult(h, ov, &n, true)
		if err != nil {
			return 0, err
		}
		return 0, windows.ERROR_OPERATION_ABORTED
	}
	var n uint32
	if err := windows.GetOverlappedResult(h, ov, &n, true); err != nil {
		return n, err
	}
	return n, nil
}

type pipeConn struct {
	h         windows.Handle
	closeEv   windows.Handle
	isServer  bool
	onClose   func()
	mu        sync.Mutex
	closed    bool
	ioWg      sync.WaitGroup
	closeOnce sync.Once
}

func newPipeConn(h windows.Handle, isServer bool, onClose func()) (*pipeConn, error) {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateEvent(pipeConn): %w", err)
	}
	return &pipeConn{h: h, closeEv: ev, isServer: isServer, onClose: onClose}, nil
}

func (c *pipeConn) beginIO() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.ioWg.Add(1)
	return true
}

func (c *pipeConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !c.beginIO() {
		return 0, io.EOF
	}
	defer c.ioWg.Done()

	ioEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ioEv)

	var ov windows.Overlapped
	ov.HEvent = ioEv
	var n uint32
	err = windows.ReadFile(c.h, p, &n, &ov)
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		n, err = waitOverlapped(c.h, &ov, c.closeEv)
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
			return int(n), io.EOF
		}
		return int(n), err
	}
	return int(n), nil
}

func (c *pipeConn) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !c.beginIO() {
		return 0, io.ErrClosedPipe
	}
	defer c.ioWg.Done()

	ioEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(ioEv)

	var ov windows.Overlapped
	ov.HEvent = ioEv
	var n uint32
	err = windows.WriteFile(c.h, p, &n, &ov)
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		n, err = waitOverlapped(c.h, &ov, c.closeEv)
	}
	if err != nil {
		return int(n), err
	}
	return int(n), nil
}

func (c *pipeConn) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		_ = windows.SetEvent(c.closeEv)
		// Wait for any in-flight overlapped Read/Write to cancel cleanly BEFORE closing h.
		c.ioWg.Wait()
		if c.h != 0 && c.h != windows.InvalidHandle {
			if c.isServer {
				_, _, _ = procDisconnectNamedPipe.Call(uintptr(c.h))
			}
			_ = windows.CloseHandle(c.h)
			c.h = 0
		}
		if c.closeEv != 0 {
			_ = windows.CloseHandle(c.closeEv)
			c.closeEv = 0
		}
		if c.onClose != nil {
			c.onClose()
		}
	})
	return nil
}

func pipeClientPeer(h windows.Handle) (PeerIdentity, error) {
	var pid uint32
	r, _, callErr := procGetNamedPipeClientProcessId.Call(uintptr(h), uintptr(unsafe.Pointer(&pid)))
	if r == 0 || pid == 0 {
		return PeerIdentity{}, fmt.Errorf("GetNamedPipeClientProcessId: %w", callErr)
	}
	sid, err := journal.ProcessUserSID(pid)
	if err != nil {
		return PeerIdentity{}, fmt.Errorf("resolve pipe peer SID (pid=%d): %w", pid, err)
	}
	return PeerIdentity{PID: pid, UserSID: sid}, nil
}

func createSameUserPipeInstance(pipeName, sddl string, firstInstance bool) (windows.Handle, error) {
	namePtr, err := syscall.UTF16PtrFromString(pipeName)
	if err != nil {
		return 0, err
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return 0, fmt.Errorf("SecurityDescriptorFromString: %w", err)
	}
	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
		InheritHandle:      0,
	}
	openMode := uint32(pipeAccessDuplex | fileFlagOverlapped)
	if firstInstance {
		openMode |= fileFlagFirstPipeInstance
	}
	h, _, err2 := procCreateNamedPipeW.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(openMode),
		uintptr(pipeTypeByte|pipeReadModeByte|pipeWait|pipeRejectRemoteClient),
		uintptr(pipeMaxInstances),
		uintptr(MaxIPCFrameBytes),
		uintptr(MaxIPCFrameBytes),
		0,
		uintptr(unsafe.Pointer(&sa)),
	)
	handle := windows.Handle(h)
	if handle == windows.InvalidHandle || handle == 0 {
		return 0, fmt.Errorf("CreateNamedPipeW(%s): %w", pipeName, err2)
	}
	return handle, nil
}

// LocalIPCServer listens on a same-user SDDL Windows Named Pipe using true
// FILE_FLAG_OVERLAPPED ConnectNamedPipe + manual-reset stopEvent (eliminating
// all accept-vs-close handle races) with FILE_FLAG_FIRST_PIPE_INSTANCE and
// PIPE_REJECT_REMOTE_CLIENTS.
type LocalIPCServer struct {
	pipeName string
	userSID  string
	sddl     string
	tickets  *journal.TicketStore
	handler  IPCHandler
	tracker  *connTracker
	stopEv   windows.Handle
	stopCh   chan struct{}
	slotCh   chan struct{}
}

// NewLocalIPCServer prepares and starts a same-user Named Pipe server.
func NewLocalIPCServer(endpointName string, tickets *journal.TicketStore, handler IPCHandler, allowed ...journal.ProcessIdentity) (*LocalIPCServer, error) {
	sid := journal.CurrentUserSID()
	sddl, err := journal.SameUserPipeSDDL(sid)
	if err != nil {
		return nil, err
	}
	pipeName := endpointName
	if !strings.HasPrefix(pipeName, `\\.\pipe\`) {
		pipeName = `\\.\pipe\` + strings.TrimLeft(pipeName, `\`)
	}
	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateEvent(stop): %w", err)
	}
	// Enforce FILE_FLAG_FIRST_PIPE_INSTANCE to defeat pre-squatted pipe hijacking.
	first, err := createSameUserPipeInstance(pipeName, sddl, true)
	if err != nil {
		_ = windows.CloseHandle(stopEv)
		return nil, err
	}
	srv := &LocalIPCServer{
		pipeName: pipeName,
		userSID:  sid,
		sddl:     sddl,
		tickets:  tickets,
		handler:  handler,
		tracker:  newConnTracker(allowed),
		stopEv:   stopEv,
		stopCh:   make(chan struct{}),
		slotCh:   make(chan struct{}, pipeMaxInstances),
	}
	srv.slotCh <- struct{}{}
	srv.tracker.wg.Add(1)
	go srv.acceptLoop(first)
	return srv, nil
}

// Endpoint returns the Windows named pipe path.
func (s *LocalIPCServer) Endpoint() string { return s.pipeName }

// waitPipeRetry returns the next retry step, or -1 on shutdown.
func (s *LocalIPCServer) waitPipeRetry(step int, released <-chan struct{}) int {
	delays := [...]time.Duration{15, 30, 60, 120, 250, 500}
	timer := time.NewTimer(delays[step] * time.Millisecond)
	defer timer.Stop()
	select {
	case <-s.stopCh:
		return -1
	case <-released:
		return 0
	case <-timer.C:
		return min(step+1, len(delays)-1)
	}
}

func (s *LocalIPCServer) acceptLoop(first windows.Handle) {
	defer s.tracker.wg.Done()
	released := make(chan struct{}, 1)
	releaseSlot := func() {
		<-s.slotCh
		select {
		case released <- struct{}{}:
		default:
		}
	}
	connectEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(first)
		releaseSlot()
		return
	}
	defer windows.CloseHandle(connectEv)

	h := first
	step := 0
	for {
		if s.tracker.isClosed() {
			_ = windows.CloseHandle(h)
			releaseSlot()
			return
		}
		_ = windows.ResetEvent(connectEv)
		var ov windows.Overlapped
		ov.HEvent = connectEv
		r, _, callErr := procConnectNamedPipe.Call(uintptr(h), uintptr(unsafe.Pointer(&ov)))
		connected := false
		if r != 0 || errors.Is(callErr, windows.ERROR_PIPE_CONNECTED) {
			connected = true
		} else if errors.Is(callErr, windows.ERROR_IO_PENDING) {
			_, wErr := waitOverlapped(h, &ov, s.stopEv)
			connected = wErr == nil
		}

		if !connected || s.tracker.isClosed() {
			_ = windows.CloseHandle(h)
			releaseSlot()
			// Our own slot release must not bypass the connect backoff.
			step = s.waitPipeRetry(step, nil)
			if step < 0 {
				return
			}
		} else {
			step = 0
			conn, err := newPipeConn(h, true, releaseSlot)
			if err != nil {
				_ = windows.CloseHandle(h)
				releaseSlot()
				return
			}
			peer, err := pipeClientPeer(h)
			if err != nil {
				_ = conn.Close()
			} else if !s.tracker.serve(conn, peer, s.userSID, s.tickets, s.handler) {
				return
			}
		}

		// Wait cancelably for a free pipe instance slot so saturating
		// pipeMaxInstances never causes acceptLoop to exit permanently.
		select {
		case s.slotCh <- struct{}{}:
		case <-s.stopCh:
			return
		}
		select {
		case <-released:
		default:
		}
		var next windows.Handle
		for {
			if s.tracker.isClosed() {
				releaseSlot()
				return
			}
			var cErr error
			next, cErr = createSameUserPipeInstance(s.pipeName, s.sddl, false)
			if cErr == nil {
				break
			}
			step = s.waitPipeRetry(step, released)
			if step < 0 {
				releaseSlot()
				return
			}
		}
		h = next
	}
}

// Close signals stopEvent (deterministically waking overlapped ConnectNamedPipe
// on the owning acceptLoop goroutine with zero handle races), closes all
// active connections, waits for handler exit, and releases stopEvent.
func (s *LocalIPCServer) Close() {
	already, active := s.tracker.beginClose()
	if already {
		return
	}
	close(s.stopCh)
	_ = windows.SetEvent(s.stopEv)
	for _, c := range active {
		_ = c.Close()
	}
	s.tracker.wg.Wait()
	if s.stopEv != 0 {
		_ = windows.CloseHandle(s.stopEv)
		s.stopEv = 0
	}
}

func dialLocalIPC(ctx context.Context, endpointName, ticket string, expected *journal.ProcessIdentity) (*LocalIPCClient, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	pipeName := endpointName
	if !strings.HasPrefix(pipeName, `\\.\pipe\`) {
		pipeName = `\\.\pipe\` + strings.TrimLeft(pipeName, `\`)
	}
	p, err := syscall.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}
	// A rejected client can disconnect before the listener replaces its
	// instance. Retry only the open, never a ticket or an RPC.
	var h windows.Handle
	until := time.Now().Add(250 * time.Millisecond)
	for {
		h, err = windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, fileFlagOverlapped, 0)
		transient := errors.Is(err, windows.ERROR_PIPE_BUSY) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND)
		if expected == nil || !transient || time.Now().After(until) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open pipe %s: %w", pipeName, err)
	}
	if expected != nil {
		var pid uint32
		ok, _, _ := procGetNamedPipeServerProcessId.Call(uintptr(h), uintptr(unsafe.Pointer(&pid)))
		sid, err := journal.ProcessUserSID(pid)
		if ok == 0 || err != nil || sid != journal.CurrentUserSID() || !MatchesProcess(pid, *expected) {
			_ = windows.CloseHandle(h)
			return nil, ErrIPCUnauthorized
		}
	}
	pc, err := newPipeConn(h, false, nil)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, err
	}
	return newAuthenticatedIPCClient(ctx, pc, ticket)
}
