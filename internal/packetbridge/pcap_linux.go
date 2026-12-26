//go:build linux

package packetbridge

import (
	"context"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// Linux uses AF_PACKET sockets instead of Npcap. Frames are captured from and
// injected into the selected NIC directly; the existing MAC translator and
// Unix-socket QEMU bridge remain unchanged.
type capture struct {
	mu        sync.Mutex
	fd        int
	ifindex   int
	ifname    string
	hostMAC   string
	closed    bool
	closeWait chan struct{}
}

func htons(v uint16) uint16 { return (v << 8) | (v >> 8) }

func newPacketSocket() (int, error) {
	return unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, int(htons(unix.ETH_P_ALL)))
}

// Available reports whether the process may open raw packet sockets.
func Available() error {
	fd, err := newPacketSocket()
	if err != nil {
		return fmt.Errorf("独立出口需要原始报文权限，请先执行：pkexec setcap cap_net_raw+ep %s（%v）", os.Args[0], err)
	}
	_ = unix.Close(fd)
	return nil
}

func openCapture(adapterGUID, hostMAC string, promisc bool) (*capture, error) {
	iface, err := net.InterfaceByName(adapterGUID)
	if err != nil {
		return nil, err
	}
	if iface.Flags&net.FlagUp == 0 {
		return nil, fmt.Errorf("adapter %s is down", adapterGUID)
	}
	fd, err := newPacketSocket()
	if err != nil {
		return nil, err
	}
	addr := &unix.SockaddrLinklayer{
		Ifindex:  iface.Index,
		Protocol: htons(unix.ETH_P_ALL),
	}
	if err := unix.Bind(fd, addr); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	// Do not feed our own injected frames back into the bridge.
	_ = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_IGNORE_OUTGOING, 1)
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	_ = promisc
	return &capture{
		fd:        fd,
		ifindex:   iface.Index,
		ifname:    iface.Name,
		hostMAC:   hostMAC,
		closeWait: make(chan struct{}),
	}, nil
}

func (c *capture) wait(ctx context.Context) error {
	c.mu.Lock()
	fd := c.fd
	closed := c.closed
	closeWait := c.closeWait
	c.mu.Unlock()
	if closed || fd <= 0 {
		return fmt.Errorf("capture closed")
	}
	pollFds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		n, err := unix.Poll(pollFds, 100)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return err
		}
		if n > 0 && pollFds[0].Revents&unix.POLLIN != 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-closeWait:
			return fmt.Errorf("capture closed")
		default:
		}
	}
}

func (c *capture) read() ([]byte, error) {
	c.mu.Lock()
	fd := c.fd
	c.mu.Unlock()
	if fd <= 0 {
		return nil, fmt.Errorf("capture closed")
	}
	buf := make([]byte, 65535)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return nil, err
	}
	if n <= 0 {
		return nil, fmt.Errorf("empty frame")
	}
	return append([]byte(nil), buf[:n]...), nil
}

func (c *capture) write(frame []byte) error     { return c.send(frame) }
func (c *capture) writeHost(frame []byte) error { return c.send(frame) }

func (c *capture) send(frame []byte) error {
	c.mu.Lock()
	fd := c.fd
	ifindex := c.ifindex
	closed := c.closed
	c.mu.Unlock()
	if closed || fd <= 0 {
		return fmt.Errorf("capture closed")
	}
	addr := &unix.SockaddrLinklayer{Ifindex: ifindex, Protocol: htons(unix.ETH_P_ALL)}
	return unix.Sendto(fd, frame, 0, addr)
}

func (c *capture) signalClose() {
	c.mu.Lock()
	c.signalCloseLocked()
	c.mu.Unlock()
}

// signalCloseLocked marks the capture closed and wakes waiters. It is safe on
// a zero-value capture (nil closeWait) and idempotent across repeated calls.
func (c *capture) signalCloseLocked() {
	c.closed = true
	if c.closeWait == nil {
		return
	}
	select {
	case <-c.closeWait:
	default:
		close(c.closeWait)
	}
}

func (c *capture) close() {
	c.mu.Lock()
	if c.fd >= 0 {
		_ = unix.Close(c.fd)
		c.fd = -1
	}
	c.closed = true
	c.mu.Unlock()
	c.signalClose()
}

func (c *capture) reopen() error {
	iface, err := net.InterfaceByName(c.ifname)
	if err != nil {
		return err
	}
	fd, err := newPacketSocket()
	if err != nil {
		return err
	}
	addr := &unix.SockaddrLinklayer{Ifindex: iface.Index, Protocol: htons(unix.ETH_P_ALL)}
	if err := unix.Bind(fd, addr); err != nil {
		_ = unix.Close(fd)
		return err
	}
	_ = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_IGNORE_OUTGOING, 1)
	_ = unix.SetNonblock(fd, true)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		_ = unix.Close(fd)
		return net.ErrClosed
	}
	if c.fd > 0 {
		_ = unix.Close(c.fd)
	}
	c.fd = fd
	c.ifindex = iface.Index
	return nil
}

var _ = time.Second

// writePackets sends a batch of guest frames over the AF_PACKET socket and
// returns how many were handed to the kernel. Linux has no batched send queue
// like Windows' PACKET_TX_RING path, so each frame is sent individually.
func (c *capture) writePackets(packets [][]byte) int {
	sent := 0
	for _, frame := range packets {
		if c.send(frame) == nil {
			sent++
		}
	}
	return sent
}
