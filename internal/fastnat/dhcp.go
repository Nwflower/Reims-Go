package fastnat

import (
	"encoding/binary"
	"net"
	"net/netip"
)

const (
	etherTypeIPv4    = 0x0800
	ipProtoUDP       = 17
	dhcpClientPort   = 68
	dhcpServerPort   = 67
	dhcpMagicCookie  = 0x63825363
	dhcpMsgDiscover  = 1
	dhcpMsgOffer     = 2
	dhcpMsgRequest   = 3
	dhcpMsgAck       = 5
	dhcpMsgNak       = 6
	dhcpLeaseSeconds = 86400
)

type dhcpServer struct {
	gatewayMAC net.HardwareAddr
	gatewayIP  [4]byte
	guestIP    [4]byte
	subnetMask [4]byte
	broadcast  [4]byte
	mtu        uint16
}

func newDHCPServer(cfg Config) *dhcpServer {
	maskBits := cfg.Subnet.Bits()
	maskVal := ^uint32(0) << (32 - maskBits)
	var mask [4]byte
	binary.BigEndian.PutUint32(mask[:], maskVal)

	netIP := cfg.Subnet.Addr().As4()
	var bcast [4]byte
	for i := 0; i < 4; i++ {
		bcast[i] = netIP[i] | ^mask[i]
	}
	return &dhcpServer{
		gatewayMAC: append(net.HardwareAddr(nil), cfg.GatewayMAC...),
		gatewayIP:  cfg.GatewayIP.As4(),
		guestIP:    cfg.GuestIP.As4(),
		subnetMask: mask,
		broadcast:  bcast,
		mtu:        uint16(cfg.MTU),
	}
}

// handleFrame inspects a raw Ethernet frame from the guest. If it is a DHCPv4
// client message (UDP 68 -> 67), it returns (replyFrame, true). Otherwise it
// returns (nil, false) so the caller can inject the frame into gVisor.
func (d *dhcpServer) handleFrame(frame []byte) ([]byte, bool) {
	if len(frame) < 14+20+8+240 {
		return nil, false
	}
	if binary.BigEndian.Uint16(frame[12:14]) != etherTypeIPv4 {
		return nil, false
	}
	ip := frame[14:]
	if ip[0]>>4 != 4 || ip[9] != ipProtoUDP {
		return nil, false
	}
	ihl := int(ip[0]&0x0f) * 4
	if ihl < 20 || len(ip) < ihl+8+240 {
		return nil, false
	}
	udp := ip[ihl:]
	srcPort := binary.BigEndian.Uint16(udp[0:2])
	dstPort := binary.BigEndian.Uint16(udp[2:4])
	if srcPort != dhcpClientPort || dstPort != dhcpServerPort {
		return nil, false
	}
	bootp := udp[8:]
	if len(bootp) < 240 || bootp[0] != 1 || bootp[1] != 1 || bootp[2] != 6 {
		return nil, false
	}
	if binary.BigEndian.Uint32(bootp[236:240]) != dhcpMagicCookie {
		return nil, false
	}
	msgType, reqIP := parseDHCPOptions(bootp[240:])
	var replyType byte
	switch msgType {
	case dhcpMsgDiscover:
		replyType = dhcpMsgOffer
	case dhcpMsgRequest:
		var ciaddr [4]byte
		copy(ciaddr[:], bootp[12:16])
		if (reqIP != ([4]byte{}) && reqIP != d.guestIP) || (ciaddr != ([4]byte{}) && ciaddr != d.guestIP) {
			replyType = dhcpMsgNak
		} else {
			replyType = dhcpMsgAck
		}
	default:
		// Consume other DHCP client messages (e.g., RELEASE/DECLINE) silently.
		return nil, true
	}
	return d.buildReplyFrame(frame[6:12], bootp, replyType), true
}

func parseDHCPOptions(opts []byte) (msgType byte, reqIP [4]byte) {
	for i := 0; i < len(opts); {
		code := opts[i]
		if code == 0 {
			i++
			continue
		}
		if code == 255 {
			break
		}
		if i+1 >= len(opts) {
			break
		}
		length := int(opts[i+1])
		if i+2+length > len(opts) {
			break
		}
		if code == 53 && length == 1 {
			msgType = opts[i+2]
		} else if code == 50 && length == 4 {
			copy(reqIP[:], opts[i+2:i+6])
		}
		i += 2 + length
	}
	return msgType, reqIP
}

func (d *dhcpServer) buildReplyFrame(srcMAC []byte, req []byte, replyType byte) []byte {
	var payload [300]byte
	payload[0] = 2 // BOOTREPLY
	payload[1] = 1 // Ethernet
	payload[2] = 6 // MAC length
	copy(payload[4:8], req[4:8])
	copy(payload[10:12], req[10:12]) // flags
	if replyType != dhcpMsgNak {
		copy(payload[16:20], d.guestIP[:])
		copy(payload[20:24], d.gatewayIP[:])
	}
	copy(payload[28:34], req[28:34]) // chaddr
	binary.BigEndian.PutUint32(payload[236:240], dhcpMagicCookie)

	pos := 240
	appendOpt := func(code byte, data ...byte) {
		payload[pos] = code
		payload[pos+1] = byte(len(data))
		copy(payload[pos+2:], data)
		pos += 2 + len(data)
	}
	appendOpt(53, replyType)
	appendOpt(54, d.gatewayIP[:]...)
	if replyType != dhcpMsgNak {
		var lease [4]byte
		binary.BigEndian.PutUint32(lease[:], dhcpLeaseSeconds)
		appendOpt(51, lease[:]...)
		appendOpt(1, d.subnetMask[:]...)
		appendOpt(3, d.gatewayIP[:]...)
		appendOpt(6, d.gatewayIP[:]...)
		appendOpt(28, d.broadcast[:]...)
		appendOpt(26, byte(d.mtu>>8), byte(d.mtu))
	}
	payload[pos] = 255
	pos++

	dhcpLen := pos
	if dhcpLen < 300 {
		dhcpLen = 300
	}
	udpLen := 8 + dhcpLen
	ipLen := 20 + udpLen
	frame := make([]byte, 14+ipLen)

	broadcastFlag := replyType == dhcpMsgNak || binary.BigEndian.Uint16(req[10:12])&0x8000 != 0
	var dstIP [4]byte
	if broadcastFlag {
		copy(frame[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
		dstIP = [4]byte{255, 255, 255, 255}
	} else {
		copy(frame[0:6], srcMAC)
		dstIP = d.guestIP
	}
	copy(frame[6:12], d.gatewayMAC)
	binary.BigEndian.PutUint16(frame[12:14], etherTypeIPv4)

	ip := frame[14 : 14+20]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(ipLen))
	ip[8] = 64
	ip[9] = ipProtoUDP
	copy(ip[12:16], d.gatewayIP[:])
	copy(ip[16:20], dstIP[:])
	binary.BigEndian.PutUint16(ip[10:12], internetChecksum(ip))

	udp := frame[14+20 : 14+20+8]
	binary.BigEndian.PutUint16(udp[0:2], dhcpServerPort)
	binary.BigEndian.PutUint16(udp[2:4], dhcpClientPort)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(frame[14+20+8:], payload[:dhcpLen])
	binary.BigEndian.PutUint16(udp[6:8], udpChecksum(d.gatewayIP, dstIP, frame[14+20:]))

	return frame
}

func internetChecksum(data []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(data); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(data[i : i+2]))
	}
	if len(data)%2 == 1 {
		sum += uint32(data[len(data)-1]) << 8
	}
	for sum > 0xffff {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func udpChecksum(srcIP, dstIP [4]byte, udpPacket []byte) uint16 {
	var sum uint32
	sum += uint32(binary.BigEndian.Uint16(srcIP[0:2]))
	sum += uint32(binary.BigEndian.Uint16(srcIP[2:4]))
	sum += uint32(binary.BigEndian.Uint16(dstIP[0:2]))
	sum += uint32(binary.BigEndian.Uint16(dstIP[2:4]))
	sum += uint32(ipProtoUDP)
	sum += uint32(len(udpPacket))
	for i := 0; i+1 < len(udpPacket); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(udpPacket[i : i+2]))
	}
	if len(udpPacket)%2 == 1 {
		sum += uint32(udpPacket[len(udpPacket)-1]) << 8
	}
	for sum > 0xffff {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	cs := ^uint16(sum)
	if cs == 0 {
		return 0xffff
	}
	return cs
}

// isGatewayIP reports whether ip matches the configured gateway.
func isGatewayIP(ip netip.Addr, gw netip.Addr) bool {
	return ip.IsValid() && ip.Unmap() == gw.Unmap()
}
