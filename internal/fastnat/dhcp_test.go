package fastnat

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
)

func buildTestDHCPRequestFrame(clientMAC net.HardwareAddr, msgType byte, broadcast bool) []byte {
	var bootp [300]byte
	bootp[0] = 1 // BOOTREQUEST
	bootp[1] = 1 // Ethernet
	bootp[2] = 6
	copy(bootp[4:8], []byte{0xde, 0xad, 0xbe, 0xef})
	if broadcast {
		binary.BigEndian.PutUint16(bootp[10:12], 0x8000)
	}
	copy(bootp[28:34], clientMAC)
	binary.BigEndian.PutUint32(bootp[236:240], dhcpMagicCookie)
	bootp[240] = 53
	bootp[241] = 1
	bootp[242] = msgType
	bootp[243] = 255

	udpLen := 8 + len(bootp)
	ipLen := 20 + udpLen
	frame := make([]byte, 14+ipLen)
	copy(frame[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	copy(frame[6:12], clientMAC)
	binary.BigEndian.PutUint16(frame[12:14], etherTypeIPv4)

	ip := frame[14 : 14+20]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:4], uint16(ipLen))
	ip[8] = 64
	ip[9] = ipProtoUDP
	copy(ip[16:20], []byte{255, 255, 255, 255})
	binary.BigEndian.PutUint16(ip[10:12], internetChecksum(ip))

	udp := frame[14+20 : 14+20+8]
	binary.BigEndian.PutUint16(udp[0:2], dhcpClientPort)
	binary.BigEndian.PutUint16(udp[2:4], dhcpServerPort)
	binary.BigEndian.PutUint16(udp[4:6], uint16(udpLen))
	copy(frame[14+20+8:], bootp[:])
	return frame
}

func TestDHCPDiscoverAndRequest(t *testing.T) {
	cfg, err := (Config{}).normalized()
	if err != nil {
		t.Fatalf("normalized: %v", err)
	}
	srv := newDHCPServer(cfg)
	clientMAC := net.HardwareAddr{0x52, 0x54, 0x00, 0xaa, 0xbb, 0xcc}

	for _, tc := range []struct {
		name      string
		reqType   byte
		wantType  byte
		broadcast bool
	}{
		{"discover_broadcast", dhcpMsgDiscover, dhcpMsgOffer, true},
		{"request_unicast", dhcpMsgRequest, dhcpMsgAck, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := buildTestDHCPRequestFrame(clientMAC, tc.reqType, tc.broadcast)
			reply, handled := srv.handleFrame(req)
			if !handled || len(reply) == 0 {
				t.Fatalf("expected DHCP reply, handled=%v len=%d", handled, len(reply))
			}
			if tc.broadcast {
				if !bytes.Equal(reply[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) {
					t.Fatalf("expected broadcast dst MAC, got %x", reply[0:6])
				}
			} else if !bytes.Equal(reply[0:6], clientMAC) {
				t.Fatalf("expected unicast client MAC %x, got %x", clientMAC, reply[0:6])
			}
			if internetChecksum(reply[14:34]) != 0 {
				t.Fatalf("invalid IPv4 header checksum in DHCP reply")
			}
			bootp := reply[14+20+8:]
			if gotIP := bootp[16:20]; !bytes.Equal(gotIP, cfg.GuestIP.AsSlice()) {
				t.Fatalf("yiaddr = %v, want %v", gotIP, cfg.GuestIP)
			}
			if gotType, _ := parseDHCPOptions(bootp[240:]); gotType != tc.wantType {
				t.Fatalf("DHCP message type = %d, want %d", gotType, tc.wantType)
			}
		})
	}
}

func TestDHCPRequestWrongIPReturnsNAK(t *testing.T) {
	cfg, err := (Config{}).normalized()
	if err != nil {
		t.Fatalf("normalized: %v", err)
	}
	srv := newDHCPServer(cfg)
	clientMAC := net.HardwareAddr{0x52, 0x54, 0x00, 0xaa, 0xbb, 0xcc}
	req := buildTestDHCPRequestFrame(clientMAC, dhcpMsgRequest, false)
	// Inject option 50 (Requested IP = 192.168.1.50) after option 53.
	bootp := req[14+20+8:]
	bootp[243] = 50
	bootp[244] = 4
	copy(bootp[245:249], []byte{192, 168, 1, 50})
	bootp[249] = 255

	reply, handled := srv.handleFrame(req)
	if !handled || len(reply) == 0 {
		t.Fatalf("expected DHCPNAK reply")
	}
	if got, _ := parseDHCPOptions(reply[14+20+8+240:]); got != dhcpMsgNak {
		t.Fatalf("DHCP message type = %d, want DHCPNAK (%d)", got, dhcpMsgNak)
	}
}

func TestARPProbeForGuestIPIsDropped(t *testing.T) {
	gw := [4]byte{10, 88, 0, 1}
	makeARP := func(targetIP [4]byte) []byte {
		f := make([]byte, 42)
		copy(f[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
		copy(f[6:12], []byte{0x52, 0x54, 0x00, 0xaa, 0xbb, 0xcc})
		binary.BigEndian.PutUint16(f[12:14], 0x0806)
		binary.BigEndian.PutUint16(f[14:16], 1)
		binary.BigEndian.PutUint16(f[16:18], 0x0800)
		f[18], f[19] = 6, 4
		binary.BigEndian.PutUint16(f[20:22], 1)
		copy(f[38:42], targetIP[:])
		return f
	}
	if !isNonGatewayARPRequest(makeARP([4]byte{10, 88, 0, 2}), gw) {
		t.Fatal("expected ARP DAD probe for GuestIP to be dropped")
	}
	if isNonGatewayARPRequest(makeARP(gw), gw) {
		t.Fatal("expected ARP request for GatewayIP to be allowed")
	}
}
