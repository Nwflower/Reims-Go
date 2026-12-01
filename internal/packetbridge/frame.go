package packetbridge

import (
	"bytes"
	"encoding/binary"
	"net"
	"sync"
)

type translator struct {
	guest, host net.HardwareAddr
	mu          sync.Mutex
	addresses   map[string]bool
}

func newTranslator(guest, host net.HardwareAddr) *translator {
	return &translator{guest: guest, host: host, addresses: map[string]bool{}}
}
func (t *translator) learn(ip []byte) {
	address := net.IP(ip)
	if !address.IsUnspecified() && !address.IsMulticast() {
		t.mu.Lock()
		if len(t.addresses) < 128 {
			t.addresses[address.String()] = true
		}
		t.mu.Unlock()
	}
}
func (t *translator) owns(ip []byte) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.addresses[net.IP(ip).String()]
}
func frameSum(data []byte) uint16 {
	var sum uint32
	for len(data) >= 2 {
		sum += uint32(binary.BigEndian.Uint16(data))
		data = data[2:]
	}
	if len(data) > 0 {
		sum += uint32(data[0]) << 8
	}
	for sum > 65535 {
		sum = (sum & 65535) + (sum >> 16)
	}
	return ^uint16(sum)
}

// 地址转换让普通 WiFi 站点只使用宿主链路地址，同时保留虚拟机独立 IP 和 DHCP 身份。
func (t *translator) outbound(frame []byte) ([]byte, bool) {
	if len(frame) < 14 || !bytes.Equal(frame[6:12], t.guest) {
		return nil, false
	}
	f := append([]byte(nil), frame...)
	copy(f[6:12], t.host)
	switch binary.BigEndian.Uint16(f[12:14]) {
	case 0x806:
		if len(f) < 42 || f[18] != 6 || f[19] != 4 {
			return nil, false
		}
		copy(f[22:28], t.host)
		t.learn(f[28:32])
	case 0x800:
		if len(f) < 34 || f[14]>>4 != 4 {
			return nil, false
		}
		t.learn(f[26:30])
		start := 14 + int(f[14]&15)*4
		if f[23] == 17 && start >= 34 && len(f) >= start+8+240 && binary.BigEndian.Uint16(f[start:start+2]) == 68 && binary.BigEndian.Uint16(f[start+2:start+4]) == 67 {
			p := f[start+8:]
			if binary.BigEndian.Uint32(p[236:240]) == 0x63825363 {
				p[10] |= 0x80
				f[start+6], f[start+7] = 0, 0
			}
		}
	case 0x86dd:
		if len(f) < 54 || f[14]>>4 != 6 {
			return nil, false
		}
		t.learn(f[22:38])
		rewriteNDP(f, t.guest, t.host)
	default:
		return nil, false
	}
	return f, true
}

func (t *translator) inbound(frame []byte) ([]byte, bool) {
	if len(frame) < 14 {
		return nil, false
	}
	multicast := frame[0]&1 != 0
	deliver := multicast
	var multicastMAC net.HardwareAddr
	switch binary.BigEndian.Uint16(frame[12:14]) {
	case 0x806:
		if len(frame) < 42 {
			return nil, false
		}
		deliver = multicast || t.owns(frame[38:42])
	case 0x800:
		if len(frame) < 34 {
			return nil, false
		}
		if net.IP(frame[30:34]).IsMulticast() {
			multicastMAC = net.HardwareAddr{1, 0, 0x5e, frame[31] & 0x7f, frame[32], frame[33]}
		}
		deliver = multicast || multicastMAC != nil || t.owns(frame[30:34])
		start := 14 + int(frame[14]&15)*4
		if frame[23] == 17 && start >= 34 && len(frame) >= start+248 && binary.BigEndian.Uint16(frame[start:start+2]) == 67 && binary.BigEndian.Uint16(frame[start+2:start+4]) == 68 {
			p := frame[start+8:]
			if binary.BigEndian.Uint32(p[236:240]) == 0x63825363 {
				if !bytes.Equal(p[28:34], t.guest) {
					return nil, false
				}
				t.learn(p[16:20])
				deliver = true
			}
		}
	case 0x86dd:
		if len(frame) < 54 {
			return nil, false
		}
		if net.IP(frame[38:54]).IsMulticast() {
			multicastMAC = append(net.HardwareAddr{0x33, 0x33}, frame[50:54]...)
		}
		deliver = multicast || multicastMAC != nil || t.owns(frame[38:54])
	default:
		return nil, false
	}
	if !deliver {
		return nil, false
	}
	f := append([]byte(nil), frame...)
	// 无线 AP 可能将 IP 组播封装为发往宿主的单播，交付客体前恢复组播地址。
	if multicastMAC != nil {
		copy(f[:6], multicastMAC)
	} else if !multicast {
		copy(f[:6], t.guest)
	}
	if binary.BigEndian.Uint16(f[12:14]) == 0x806 && bytes.Equal(f[32:38], t.host) {
		copy(f[32:38], t.guest)
	}
	return f, true
}

func rewriteNDP(frame []byte, from, to []byte) {
	if len(frame) < 62 || frame[20] != 58 {
		return
	}
	length := int(binary.BigEndian.Uint16(frame[18:20]))
	if length < 8 || 54+length > len(frame) {
		return
	}
	icmp := frame[54 : 54+length]
	start := 0
	switch icmp[0] {
	case 133:
		start = 8
	case 134:
		start = 16
	case 135, 136:
		start = 24
	default:
		return
	}
	changed := false
	for p := start; p+2 <= len(icmp); {
		n := int(icmp[p+1]) * 8
		if n == 0 || p+n > len(icmp) {
			return
		}
		if (icmp[p] == 1 || icmp[p] == 2) && n == 8 && bytes.Equal(icmp[p+2:p+8], from) {
			copy(icmp[p+2:p+8], to)
			changed = true
		}
		p += n
	}
	if changed {
		icmp[2], icmp[3] = 0, 0
		pseudo := append([]byte(nil), frame[22:54]...)
		pseudo = append(pseudo, byte(length>>24), byte(length>>16), byte(length>>8), byte(length), 0, 0, 0, 58)
		pseudo = append(pseudo, icmp...)
		binary.BigEndian.PutUint16(icmp[2:4], frameSum(pseudo))
	}
}
