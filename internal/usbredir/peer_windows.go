//go:build windows

package usbredir

import (
	"encoding/binary"
	"fmt"
	"net"
	"syscall"
	"unsafe"
)

const (
	afINET              = 2
	afINET6             = 23
	tcpTableOwnerPIDAll = 5
	errInsufficientBuf  = 122
)

var (
	modIPHlpAPI             = syscall.NewLazyDLL("iphlpapi.dll")
	procGetExtendedTcpTable = modIPHlpAPI.NewProc("GetExtendedTcpTable")
)

type mibTCPRowOwnerPID struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPID  uint32
}

type mibTCP6RowOwnerPID struct {
	LocalAddr     [16]byte
	LocalScopeID  uint32
	LocalPort     uint32
	RemoteAddr    [16]byte
	RemoteScopeID uint32
	RemotePort    uint32
	State         uint32
	OwningPID     uint32
}

// VerifyLoopbackPeerPID verifies on Windows via iphlpapi!GetExtendedTcpTable
// that the remote side of the accepted loopback TCP connection is owned by
// expectedPID (the target VM's QEMU process).
func VerifyLoopbackPeerPID(conn net.Conn, expectedPID int) error {
	if expectedPID <= 0 {
		return ErrInvalidPeerPID
	}
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return fmt.Errorf("%w: non-TCP connection %T", ErrPeerNotFound, conn)
	}
	localAddr, ok1 := tcpConn.LocalAddr().(*net.TCPAddr)
	remoteAddr, ok2 := tcpConn.RemoteAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return fmt.Errorf("%w: non-TCP addresses", ErrPeerNotFound)
	}
	if !remoteAddr.IP.IsLoopback() {
		return fmt.Errorf("%w: remote %s is not loopback", ErrPeerPIDMismatch, remoteAddr.IP)
	}

	var (
		ownerPID uint32
		found    bool
		err      error
	)
	if l4, r4 := localAddr.IP.To4(), remoteAddr.IP.To4(); l4 != nil && r4 != nil {
		ownerPID, found, err = lookupTCPv4PeerPID(r4, uint16(remoteAddr.Port), l4, uint16(localAddr.Port))
	} else {
		l16, r16 := localAddr.IP.To16(), remoteAddr.IP.To16()
		if l16 == nil || r16 == nil {
			return fmt.Errorf("%w: invalid IP address", ErrPeerNotFound)
		}
		ownerPID, found, err = lookupTCPv6PeerPID(r16, uint16(remoteAddr.Port), l16, uint16(localAddr.Port))
	}
	if err != nil {
		return fmt.Errorf("lookup loopback TCP peer PID: %w", err)
	}
	if !found {
		return fmt.Errorf("%w (%s -> %s)", ErrPeerNotFound, remoteAddr, localAddr)
	}
	if int(ownerPID) != expectedPID {
		return fmt.Errorf("%w: got PID %d, want %d", ErrPeerPIDMismatch, ownerPID, expectedPID)
	}
	return nil
}

func ntohsPort(raw uint32) uint16 {
	return uint16((raw&0xff)<<8 | (raw>>8)&0xff)
}

func getExtendedTCPTable(family uint32) ([]byte, error) {
	var size uint32
	for attempt := 0; attempt < 5; attempt++ {
		var bufPtr uintptr
		var buf []byte
		if size > 0 {
			buf = make([]byte, size)
			bufPtr = uintptr(unsafe.Pointer(&buf[0]))
		}
		r1, _, _ := procGetExtendedTcpTable.Call(
			bufPtr,
			uintptr(unsafe.Pointer(&size)),
			0, // bOrder = FALSE
			uintptr(family),
			tcpTableOwnerPIDAll,
			0,
		)
		if r1 == 0 {
			return buf[:size], nil
		}
		if r1 == errInsufficientBuf {
			continue
		}
		return nil, syscall.Errno(r1)
	}
	return nil, fmt.Errorf("GetExtendedTcpTable buffer did not stabilize")
}

func lookupTCPv4PeerPID(peerIP net.IP, peerPort uint16, serverIP net.IP, serverPort uint16) (uint32, bool, error) {
	buf, err := getExtendedTCPTable(afINET)
	if err != nil {
		return 0, false, err
	}
	if len(buf) < 4 {
		return 0, false, nil
	}
	numEntries := int(binary.LittleEndian.Uint32(buf[:4]))
	rowSize := int(unsafe.Sizeof(mibTCPRowOwnerPID{}))
	if len(buf) < 4+numEntries*rowSize {
		numEntries = (len(buf) - 4) / rowSize
	}
	wantPeerAddr := binary.LittleEndian.Uint32(peerIP)
	wantServerAddr := binary.LittleEndian.Uint32(serverIP)

	base := unsafe.Add(unsafe.Pointer(&buf[0]), 4)
	for i := 0; i < numEntries; i++ {
		row := (*mibTCPRowOwnerPID)(unsafe.Add(base, i*rowSize))
		if row.LocalAddr == wantPeerAddr &&
			ntohsPort(row.LocalPort) == peerPort &&
			row.RemoteAddr == wantServerAddr &&
			ntohsPort(row.RemotePort) == serverPort {
			return row.OwningPID, true, nil
		}
	}
	return 0, false, nil
}

func lookupTCPv6PeerPID(peerIP net.IP, peerPort uint16, serverIP net.IP, serverPort uint16) (uint32, bool, error) {
	buf, err := getExtendedTCPTable(afINET6)
	if err != nil {
		return 0, false, err
	}
	if len(buf) < 4 {
		return 0, false, nil
	}
	numEntries := int(binary.LittleEndian.Uint32(buf[:4]))
	rowSize := int(unsafe.Sizeof(mibTCP6RowOwnerPID{}))
	if len(buf) < 4+numEntries*rowSize {
		numEntries = (len(buf) - 4) / rowSize
	}
	var wantPeer, wantServer [16]byte
	copy(wantPeer[:], peerIP)
	copy(wantServer[:], serverIP)

	base := unsafe.Add(unsafe.Pointer(&buf[0]), 4)
	for i := 0; i < numEntries; i++ {
		row := (*mibTCP6RowOwnerPID)(unsafe.Add(base, i*rowSize))
		if row.LocalAddr == wantPeer &&
			ntohsPort(row.LocalPort) == peerPort &&
			row.RemoteAddr == wantServer &&
			ntohsPort(row.RemotePort) == serverPort {
			return row.OwningPID, true, nil
		}
	}
	return 0, false, nil
}
