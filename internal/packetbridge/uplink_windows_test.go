//go:build windows

package packetbridge

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func stackTestInterface(index int) net.Interface {
	return net.Interface{Index: index, Name: "renamed adapter", MTU: 1492,
		HardwareAddr: net.HardwareAddr{2, 0, 0, 0, 0, byte(index)}, Flags: net.FlagUp | net.FlagBroadcast}
}

func TestSelectStackInterfaceFollowsExternalSwitch(t *testing.T) {
	interfaces := []net.Interface{stackTestInterface(36), stackTestInterface(57), stackTestInterface(17)}
	stack := []ifStackRow{{57, 84}, {84, 83}, {83, 55}, {55, 4}, {36, 32}, {45, 17}, {55, 4}, {4, 55}}
	iface, err := selectStackInterface(4, interfaces, stack)
	if err != nil || iface == nil || iface.Index != 57 || iface.MTU != 1492 {
		t.Fatalf("未找到所选物理出口关联的管理虚拟网卡: iface=%v err=%v", iface, err)
	}
	if !bytes.Equal(iface.HardwareAddr, interfaces[1].HardwareAddr) {
		t.Fatal("没有保留管理虚拟网卡的链路地址")
	}
}

func TestSelectStackInterfaceRejectsAmbiguousSwitch(t *testing.T) {
	interfaces := []net.Interface{stackTestInterface(57), stackTestInterface(58)}
	iface, err := selectStackInterface(4, interfaces, []ifStackRow{{55, 4}, {57, 55}, {58, 55}})
	var coded *i18n.CodedError
	if iface != nil || !errors.As(err, &coded) || coded.Code != "E_NETWORK_ADAPTER_AMBIGUOUS" {
		t.Fatalf("多个管理虚拟网卡时不应任意选取出口: iface=%v err=%v", iface, err)
	}
}

func TestSelectStackInterfaceDoesNotUseOtherNetworks(t *testing.T) {
	for _, flags := range []net.Flags{0, net.FlagUp | net.FlagLoopback, net.FlagUp | net.FlagPointToPoint} {
		unusable := stackTestInterface(57)
		unusable.Flags = flags
		iface, err := selectStackInterface(4, []net.Interface{unusable, stackTestInterface(36)}, []ifStackRow{{57, 4}, {36, 32}})
		if err != nil || iface != nil {
			t.Fatalf("使用了断开的接口、隧道或其他交换机: iface=%v err=%v", iface, err)
		}
	}
}

// 此用例只读本机接口关系，并验证无 IP 的物理出口能解析到管理虚拟网卡。
func TestHyperVUplinkResolutionIntegration(t *testing.T) {
	if os.Getenv("REIMS_GO_TEST_NPCAP_HOST_ACCESS") != "1" {
		t.Skip("需要显式启用真实 Hyper-V 出口验收")
	}
	adapters, err := ListAdapters(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mapped := 0
	for _, adapter := range adapters {
		if adapter.Status != "Up" {
			continue
		}
		iface, translateMAC, err := resolveAdapter(adapter.GUID, adapter.Index, &adapter.Wireless)
		if err != nil {
			t.Fatal(err)
		}
		if iface.Index == adapter.Index {
			continue
		}
		mapped++
		if translateMAC != adapter.Wireless {
			t.Fatal("交换机管理接口改变了物理出口的链路转换策略")
		}
		if iface.captureGUID == adapter.GUID {
			t.Fatal("捕获端点仍指向不承载 IP 的物理网卡")
		}
		addrs, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		host := newHostLink(iface.Interface)
		owned := 0
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsMulticast() {
				if !host.owns(ip) {
					t.Fatal("宿主投递没有读取关联虚拟网卡的地址")
				}
				owned++
			}
		}
		if owned == 0 {
			t.Fatal("关联虚拟网卡没有可用于宿主投递的地址")
		}
		t.Logf("物理出口 %s -> %s，识别到 %d 个宿主地址", adapter.Name, iface.Name, owned)
	}
	if mapped == 0 {
		t.Skip("本机没有可验收的外部虚拟交换机出口")
	}
}
