//go:build windows

package packetbridge

import (
	"io"
	"net"
	"os"
	"testing"
	"time"
)

// stubConn 让 writeFrame 在测试里命中指定的写错误。
type stubConn struct {
	writeErr error
	closed   bool
}

func (c *stubConn) Read([]byte) (int, error)  { return 0, io.EOF }
func (c *stubConn) Write([]byte) (int, error) { return 0, c.writeErr }
func (c *stubConn) Close() error              { c.closed = true; return nil }
func (c *stubConn) LocalAddr() net.Addr       { return nil }
func (c *stubConn) RemoteAddr() net.Addr      { return nil }
func (c *stubConn) SetDeadline(time.Time) error {
	return nil
}
func (c *stubConn) SetReadDeadline(time.Time) error {
	return nil
}
func (c *stubConn) SetWriteDeadline(time.Time) error {
	return nil
}

// TestWriteFrameKeepsChannelOnWriteTimeout 覆盖客体暂不接收时的背压：
// 整帧未写出时只丢帧，通道保持打开。
func TestWriteFrameKeepsChannelOnWriteTimeout(t *testing.T) {
	conn := &stubConn{writeErr: os.ErrDeadlineExceeded}
	b := &Bridge{conn: conn}
	b.writeFrame(make([]byte, 4+65536), make([]byte, 64))
	if conn.closed {
		t.Fatal("write timeout closed the bridge channel")
	}
	if got := b.dropped.Load(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
}

// TestWriteFrameClosesChannelOnWriteError 覆盖真实写错误：通道必须关闭，等待 QEMU 重连。
func TestWriteFrameClosesChannelOnWriteError(t *testing.T) {
	conn := &stubConn{writeErr: io.ErrClosedPipe}
	b := &Bridge{conn: conn}
	b.writeFrame(make([]byte, 4+65536), make([]byte, 64))
	if !conn.closed {
		t.Fatal("real write error left the bridge channel open")
	}
	if got := b.dropped.Load(); got != 0 {
		t.Fatalf("dropped = %d, want 0", got)
	}
}
