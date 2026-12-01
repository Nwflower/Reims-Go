package reims

import (
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

var guestNetworkIDs = map[string]bool{"reimstools-net": true, "reimstools-nic": true, "reimstools-out": true, "reimstools-in": true, "reimstools-filter": true}

// StripGuestToolsNetworkArgs 仅清理应用拥有的管理通道，不触碰主网卡或自定义网络。
func StripGuestToolsNetworkArgs(extra string) string {
	args, err := ShellArgs(extra)
	if err != nil {
		return extra
	}
	clean := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) && (args[i] == "-netdev" || args[i] == "-device" || args[i] == "-chardev" || args[i] == "-object") && guestNetworkIDs[qemuField(args[i+1], "id")] {
			i++
			continue
		}
		clean = append(clean, args[i])
	}
	return JoinShellArgs(clean)
}

// GuestToolsNetworkArgs 为桥接客体建立独立管理网卡；DHCP 由界面进程移除路由和 DNS。
func GuestToolsNetworkArgs(vmDir string, outPort, inPort int) ([]string, error) {
	if vmDir == "" || outPort <= 0 || outPort > 65535 || inPort <= 0 || inPort > 65535 || outPort == inPort {
		return nil, networkmsg.Error("management_ports", nil)
	}
	hash := sha256.Sum256([]byte(strings.ToLower(strings.ReplaceAll(vmDir, "/", `\`))))
	mac := fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", hash[0], hash[1], hash[2], hash[3], hash[4])
	return []string{
		"-netdev", "user,id=reimstools-net,ipv6=off",
		"-device", "virtio-net-pci,id=reimstools-nic,netdev=reimstools-net,mac=" + mac,
		"-chardev", fmt.Sprintf("socket,id=reimstools-out,host=127.0.0.1,port=%d,reconnect-ms=1000", outPort),
		"-chardev", fmt.Sprintf("socket,id=reimstools-in,host=127.0.0.1,port=%d,reconnect-ms=1000", inPort),
		"-object", "filter-redirector,id=reimstools-filter,netdev=reimstools-net,queue=tx,outdev=reimstools-out,indev=reimstools-in",
	}, nil
}
