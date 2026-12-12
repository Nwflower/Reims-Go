package reims

import (
	"crypto/sha256"
	"fmt"
	"strings"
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

func managementNICMAC(vmDir string) string {
	hash := sha256.Sum256([]byte(strings.ToLower(strings.ReplaceAll(vmDir, "/", `\`))))
	return fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", hash[0], hash[1], hash[2], hash[3], hash[4])
}

func quoteQEMUArgIfNeeded(val string) string {
	if strings.ContainsAny(val, " \t") {
		return `"` + strings.ReplaceAll(val, `"`, `\"`) + `"`
	}
	return val
}

// GuestToolsNetworkUnixArgs 为桥接客体建立基于 AF_UNIX 的独立管理网卡；DHCP 由管理器进程移除路由和 DNS。
func GuestToolsNetworkUnixArgs(vmDir, outSock, inSock string) ([]string, error) {
	if strings.TrimSpace(vmDir) == "" || strings.TrimSpace(outSock) == "" || strings.TrimSpace(inSock) == "" || outSock == inSock {
		return nil, networkError("management_ports", nil)
	}
	mac := managementNICMAC(vmDir)
	return []string{
		"-netdev", "user,id=reimstools-net,ipv6=off",
		"-device", "virtio-net-pci,id=reimstools-nic,netdev=reimstools-net,mac=" + mac,
		"-chardev", quoteQEMUArgIfNeeded(fmt.Sprintf("socket,id=reimstools-out,path=%s,reconnect-ms=1000", EscapeQEMUOptPath(outSock))),
		"-chardev", quoteQEMUArgIfNeeded(fmt.Sprintf("socket,id=reimstools-in,path=%s,reconnect-ms=1000", EscapeQEMUOptPath(inSock))),
		"-object", "filter-redirector,id=reimstools-filter,netdev=reimstools-net,queue=tx,outdev=reimstools-out,indev=reimstools-in",
	}, nil
}
