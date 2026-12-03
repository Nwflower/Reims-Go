//go:build windows

package packetbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"testing"
	"time"
)

// 此用例只向当前接口自己的地址注入测试 UDP，不修改接口、路由、防火墙或虚拟机。
func TestNpcapHostReceiveIntegration(t *testing.T) {
	if os.Getenv("REIMS_GO_TEST_NPCAP_HOST_ACCESS") != "1" {
		t.Skip("需要显式启用真实 Npcap 宿主接收验收")
	}
	adapters, err := ListAdapters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tested := 0
	for _, adapter := range adapters {
		if adapter.Status != "Up" {
			continue
		}
		iface, _, err := resolveAdapter(adapter.GUID, adapter.Index, nil)
		if err != nil {
			t.Fatal(err)
		}
		addrs, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		for _, version := range []byte{4, 6} {
			var hostIP net.IP
			for _, addr := range addrs {
				ip, _, err := net.ParseCIDR(addr.String())
				if err == nil && ip.IsGlobalUnicast() && (ip.To4() != nil) == (version == 4) {
					hostIP = ip
					break
				}
			}
			if hostIP == nil {
				continue
			}
			tested++
			name := adapter.Name + map[byte]string{4: "/IPv4", 6: "/IPv6"}[version]
			t.Run(name, func(t *testing.T) {
				cap, err := openCapture(iface.captureGUID, iface.HardwareAddr.String(), !adapter.Wireless)
				if err != nil {
					t.Fatal(err)
				}
				defer cap.close()
				network := map[byte]string{4: "udp4", 6: "udp6"}[version]
				server, err := net.ListenUDP(network, &net.UDPAddr{IP: hostIP})
				if err != nil {
					t.Fatal(err)
				}
				defer server.Close()
				frame := testHostIPFrame(version, 17, 128)
				copy(frame[:6], iface.HardwareAddr)
				copy(frame[6:12], []byte{2, 0, 0, 0, 0, 0x51})
				header := 20
				if version == 4 {
					copy(frame[26:30], net.ParseIP("198.18.0.123").To4())
					copy(frame[30:34], hostIP.To4())
				} else {
					header = 40
					copy(frame[22:38], net.ParseIP("2001:db8::123").To16())
					copy(frame[38:54], hostIP.To16())
				}
				binary.BigEndian.PutUint16(frame[14+header+2:14+header+4], uint16(server.LocalAddr().(*net.UDPAddr).Port))
				frame = normalizeHostFrames(frame, iface.MTU)[0]
				ctx, cancel := context.WithCancel(context.Background())
				h := &uplinkHub{host: newHostLink(iface.Interface), capture: cap, ctx: ctx, cancel: cancel, hostSend: make(chan hostPacket, 4)}
				b := &Bridge{ctx: ctx}
				h.wg.Add(1)
				go h.writeHost()
				defer func() { cancel(); h.wg.Wait() }()
				if !h.forwardHost(b, frame) {
					t.Fatal("本机目标报文未进入本地投递路径")
				}
				_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
				buf := make([]byte, 512)
				n, _, err := server.ReadFromUDP(buf)
				if err != nil {
					t.Fatalf("Windows 未收到接收侧注入的 UDP（可能被本机防火墙拒绝，测试不会改规则）: %v; dropped=%d", err, b.Dropped())
				}
				if !bytes.Equal(buf[:n], frame[14+header+8:]) {
					t.Fatal("真实接收端的数据不一致")
				}
			})
		}
	}
	if tested == 0 {
		t.Fatal("没有可验收的已连接物理接口地址")
	}
}
