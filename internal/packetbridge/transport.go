package packetbridge

import (
	"encoding/binary"
	"net"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

// FyRun's SwitchPort reads this server greeting before sending any frames.
// A zero final byte selects the plain Ethernet switch without a NAT lease.
const switchHello = "RVS1\x00"
const maxSwitchFrame = 2048

func (cfg Config) endpoint() (string, error) {
	if err := RequireUnixEndpoint(cfg.SocketPath, cfg.Port); err != nil {
		return "", err
	}
	if cfg.FyRunPath != "" {
		if cfg.QEMUPath != "" {
			return "", networkmsg.Error("packet_peer", nil)
		}
		return switchAddress(cfg.SocketPath)
	}
	return cfg.SocketPath, nil
}

func (cfg Config) greet(conn net.Conn) bool {
	if cfg.FyRunPath == "" {
		return true
	}
	if err := conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		return false
	}
	n, err := conn.Write([]byte(switchHello))
	return err == nil && n == len(switchHello)
}

type frameFormat struct {
	header, limit int
}

func (cfg Config) framing() frameFormat {
	if cfg.FyRunPath != "" {
		return frameFormat{2, maxSwitchFrame}
	}
	return frameFormat{4, maxGuestFrame}
}

func (f frameFormat) length(header []byte) int {
	if f.header == 2 {
		return int(binary.BigEndian.Uint16(header))
	}
	return int(binary.BigEndian.Uint32(header))
}

func (f frameFormat) putLength(header []byte, size int) {
	if f.header == 2 {
		binary.BigEndian.PutUint16(header, uint16(size))
	} else {
		binary.BigEndian.PutUint32(header, uint32(size))
	}
}

// RequireUnixEndpoint 禁止通过 TCP 恢复旧通道，包括同时残留路径和端口的混合配置。
func RequireUnixEndpoint(socketPath string, legacyPort int) error {
	if strings.TrimSpace(socketPath) == "" || legacyPort != 0 {
		return networkmsg.Error("legacy_transport", nil)
	}
	return nil
}
