package reims

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims/qemuargs"
)

// PacketBridgeID 是管理器主联网通道，区别于 Guest Tools 的专用管理通道。
const PacketBridgeID = "reimsbridge0"

func networkError(key string, cause error) *i18n.CodedError {
	return i18n.NewCodedError(i18n.EnUS, "E_NETWORK_"+strings.ToUpper(key), "network.err."+key, nil, cause)
}

func ShellArgs(s string) ([]string, error) { return qemuargs.ShellArgs(s) }
func JoinShellArgs(args []string) string   { return qemuargs.JoinShellArgs(args) }
func qemuFields(s string) []string         { return qemuargs.Fields(s) }
func qemuField(s, key string) string       { return qemuargs.Field(s, key) }

type mainNetwork struct {
	backend, device   string
	backends, devices int
}

func isMainNetworkID(id string) bool { return id == "net0" || id == PacketBridgeID }

func findMainNetwork(args []string) (mainNetwork, error) {
	var n mainNetwork
	for i := 0; i < len(args); i++ {
		arg := args[i]
		// 上游关闭内置网络时用 none 抑制 QEMU 默认网卡。
		if (arg == "-nic" || arg == "-net") && i+1 < len(args) && args[i+1] == "none" {
			i++
			continue
		}
		for _, option := range []string{"-nic", "-net", "-readconfig"} {
			if arg == option || strings.HasPrefix(arg, option+"=") {
				return n, networkError("args_entry", nil)
			}
		}
		if strings.HasPrefix(arg, "-netdev=") || strings.HasPrefix(arg, "-device=") {
			return n, networkError("args_separate", nil)
		}
		if arg != "-netdev" && arg != "-device" {
			continue
		}
		if i+1 >= len(args) {
			return n, networkError("args_value", nil)
		}
		value := args[i+1]
		if qemuField(value, "id") == "\x00duplicate" || qemuField(value, "netdev") == "\x00duplicate" {
			return n, networkError("args_duplicate_field", nil)
		}
		if arg == "-netdev" && isMainNetworkID(qemuField(value, "id")) {
			n.backend = value
			n.backends++
		}
		if arg == "-device" && isMainNetworkID(qemuField(value, "netdev")) {
			n.device = value
			n.devices++
		}
	}
	if n.backends > 1 || n.devices > 1 {
		return n, networkError("args_duplicate_main", nil)
	}
	return n, nil
}

func isPacketBridgeBackend(backend string) bool {
	return packetBackendSocket(backend) != "" || packetBackendPort(backend) > 0
}

// NetworkMode 仅识别内置网络与管理器的 Npcap 通道（AF_UNIX 或兼容旧版回环 TCP），其他拓扑交由用户管理。
func NetworkMode(enabled bool, extra string) string {
	args, err := ShellArgs(extra)
	if err != nil {
		return "custom"
	}
	n, err := findMainNetwork(args)
	if err != nil || (enabled && (n.backends > 0 || n.devices > 0)) {
		return "custom"
	}
	if n.backends == 1 && n.devices == 1 && isPacketBridgeBackend(n.backend) && qemuField(n.device, "netdev") == PacketBridgeID {
		return "bridge"
	}
	if n.backends > 0 || n.devices > 0 {
		return "custom"
	}
	if enabled {
		return "nat"
	}
	return "off"
}

// StripPacketBridgeArgs 仅剥离管理器拥有的 reimsbridge0 桥接主网卡参数，不触碰用户自定义参数。
func StripPacketBridgeArgs(extra string) string {
	args, err := ShellArgs(extra)
	if err != nil {
		return extra
	}
	clean := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if i+1 < len(args) {
			if (args[i] == "-netdev" && qemuField(args[i+1], "id") == PacketBridgeID) ||
				(args[i] == "-device" && qemuField(args[i+1], "netdev") == PacketBridgeID) {
				i++
				continue
			}
		}
		clean = append(clean, args[i])
	}
	return JoinShellArgs(clean)
}

// BuildNetworkExtra 只替换 net0/reimsbridge0；保留其他网卡、设备与用户参数。
func BuildNetworkExtra(extra, mode string) (string, error) {
	if mode != "nat" && mode != "off" {
		return "", networkError("mode_invalid", nil)
	}
	args, err := cleanMainNetwork(StripGuestToolsNetworkArgs(extra))
	if err != nil {
		return "", err
	}
	return JoinShellArgs(args), nil
}

func cleanMainNetwork(extra string) ([]string, error) {
	args, err := ShellArgs(extra)
	if err != nil {
		return nil, err
	}
	_, err = findMainNetwork(args)
	if err != nil {
		return nil, err
	}
	clean := make([]string, 0, len(args)+4)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if i+1 < len(args) {
			value := args[i+1]
			if (arg == "-netdev" && isMainNetworkID(qemuField(value, "id"))) || (arg == "-device" && isMainNetworkID(qemuField(value, "netdev"))) {
				i++
				continue
			}
			if arg == "-set" && strings.HasPrefix(value, "netdev.net0.") {
				if value != "netdev.net0.ipv6=on" && value != "netdev.net0.ipv6=off" {
					return nil, networkError("args_custom_override", nil)
				}
				i++
				continue
			}
		}
		clean = append(clean, arg)
	}
	return clean, nil
}

// CommandText 仅用于内存中的网络验证，禁止输出完整命令。
func (c *Client) CommandText(ctx context.Context, name string) (string, error) {
	var out, stderr bytes.Buffer
	if err := c.run(ctx, &out, &stderr, "command", name); err != nil {
		return "", networkError("args_generated_read", nil)
	}
	return out.String(), nil
}

func VerifyNetworkCommand(command, mode string) error {
	args, err := ShellArgs(command)
	if err != nil {
		return err
	}
	n, err := findMainNetwork(args)
	if err != nil {
		return err
	}
	if mode == "off" && n.backends == 0 && n.devices == 0 {
		return nil
	}
	if n.backends == 1 && n.devices == 1 {
		if mode == "bridge" && isPacketBridgeBackend(n.backend) && qemuField(n.device, "netdev") == PacketBridgeID {
			return nil
		}
		if mode == "nat" && strings.HasPrefix(n.backend, "user,") {
			return nil
		}
	}
	if mode == "nat" && n.backends == 1 && n.devices == 0 && strings.HasPrefix(n.backend, "user,") && hasWirelessNATHub(args) {
		return nil
	}
	return networkError("args_generated_mismatch", nil)
}

func hasWirelessNATHub(args []string) bool {
	want := map[string]string{
		"lan0":   "hubport,id=lan0,hubid=0,netdev=net0",
		"wired0": "hubport,id=wired0,hubid=0",
		"wifi0":  "hubport,id=wifi0,hubid=0",
	}
	var wired, wifi int
	for i := 0; i+1 < len(args); i++ {
		value := args[i+1]
		switch args[i] {
		case "-netdev":
			id := qemuField(value, "id")
			switch id {
			case "lan0", "wired0", "wifi0":
				if want[id] != value {
					return false
				}
				delete(want, id)
			}
		case "-device":
			switch {
			case strings.HasPrefix(value, "virtio-net-pci,") && qemuField(value, "id") == "net0" && qemuField(value, "netdev") == "wired0":
				wired++
			case strings.HasPrefix(value, "reims-wlan,") && qemuField(value, "id") == "wlan" &&
				qemuField(value, "netdev") == "wifi0" && qemuField(value, "wired") == "wired0" &&
				qemuField(value, "radio") == "native-wifi":
				wifi++
			}
		}
	}
	return len(want) == 0 && wired == 1 && wifi == 1
}

func packetBackendPort(backend string) int {
	if !strings.HasPrefix(backend, "stream,") || qemuField(backend, "id") != PacketBridgeID || qemuField(backend, "server") != "off" || qemuField(backend, "addr.type") != "inet" || qemuField(backend, "addr.host") != "127.0.0.1" {
		return 0
	}
	port, err := strconv.Atoi(qemuField(backend, "addr.port"))
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

func packetBackendSocket(backend string) string {
	if !strings.HasPrefix(backend, "stream,") || qemuField(backend, "id") != PacketBridgeID || qemuField(backend, "server") != "off" || qemuField(backend, "addr.type") != "unix" {
		return ""
	}
	path := strings.TrimSpace(qemuField(backend, "addr.path"))
	if path == "\x00duplicate" {
		return ""
	}
	return path
}

func PacketBridgePort(extra string) int {
	args, err := ShellArgs(extra)
	if err != nil {
		return 0
	}
	main, err := findMainNetwork(args)
	if err != nil {
		return 0
	}
	return packetBackendPort(main.backend)
}

func PacketBridgeSocket(extra string) string {
	args, err := ShellArgs(extra)
	if err != nil {
		return ""
	}
	main, err := findMainNetwork(args)
	if err != nil {
		return ""
	}
	return packetBackendSocket(main.backend)
}

// RequireUnixNetworkTransports 在恢复已封存参数前检查管理器拥有的全部帧通道。
func RequireUnixNetworkTransports(extra string) error {
	args, err := ShellArgs(extra)
	if err != nil {
		return err
	}
	for i := 0; i < len(args); i++ {
		option, value, inline := strings.Cut(args[i], "=")
		if option != "-netdev" && option != "-chardev" {
			continue
		}
		if !inline {
			if i+1 == len(args) {
				return networkError("legacy_transport", nil)
			}
			i++
			value = args[i]
		}
		id := qemuField(value, "id")
		for _, field := range qemuFields(value) {
			if (field == "id="+PacketBridgeID || field == "id=reimstools-out" || field == "id=reimstools-in") && id != strings.TrimPrefix(field, "id=") {
				return networkError("legacy_transport", nil)
			}
		}
		if option == "-netdev" && id == PacketBridgeID {
			if packetBackendSocket(value) == "" || hasQEMUField(value, "addr.host", "addr.port") {
				return networkError("legacy_transport", nil)
			}
		}
		if option == "-chardev" && (id == "reimstools-out" || id == "reimstools-in") {
			path := qemuField(value, "path")
			if !strings.HasPrefix(value, "socket,") || strings.TrimSpace(path) == "" || path == "\x00duplicate" || hasQEMUField(value, "host", "port") {
				return networkError("legacy_transport", nil)
			}
		}
	}
	return nil
}

func hasQEMUField(value string, keys ...string) bool {
	for _, field := range qemuFields(value) {
		key, _, ok := strings.Cut(field, "=")
		if ok {
			for _, expected := range keys {
				if key == expected {
					return true
				}
			}
		}
	}
	return false
}

// CheckManagedBridge preserves topology errors that NetworkMode represents as
// "custom". An unrelated custom backend can still be managed by the user.
func (r NetworkRecord) CheckManagedBridge(extra string) error {
	if r.Mode != "bridge" || !strings.Contains(extra, PacketBridgeID) {
		return nil
	}
	args, err := ShellArgs(extra)
	if err != nil {
		return err
	}
	for i, arg := range args {
		value, inline := strings.CutPrefix(arg, "-netdev=")
		if arg == "-netdev" && i+1 < len(args) {
			value = args[i+1]
		} else if !inline {
			continue
		}
		for _, field := range qemuFields(value) {
			if field == "id="+PacketBridgeID {
				_, err := findMainNetwork(args)
				return err
			}
		}
	}
	return nil
}

// SavedBridgeMAC reads the address of the device attached to reimsbridge0.
// QEMU assigns an address at runtime when the saved MAC is all zeros.
func SavedBridgeMAC(extra string) (string, error) {
	args, err := ShellArgs(extra)
	if err != nil {
		return "", err
	}
	main, err := findMainNetwork(args)
	if err != nil {
		return "", err
	}
	value := qemuField(main.device, "mac")
	if qemuField(main.device, "netdev") != PacketBridgeID || value == "\x00duplicate" {
		return "", networkError("args_mac_missing", nil)
	}
	id := qemuField(main.device, "id")
	for i := 0; i < len(args); i++ {
		option, assignment, inline := strings.Cut(args[i], "=")
		if option != "-set" && option != "--set" {
			continue
		}
		if !inline {
			i++
			if i == len(args) {
				return "", networkError("args_value", nil)
			}
			assignment = args[i]
		}
		key, mac, ok := strings.Cut(assignment, "=")
		if !strings.HasPrefix(key, "device.") || !strings.HasSuffix(key, ".mac") {
			continue
		}
		if !ok || id == "" {
			return "", networkError("args_mac_missing", nil)
		}
		if key == "device."+id+".mac" {
			value = mac
		}
	}
	if value == "" {
		return "", networkError("args_mac_missing", nil)
	}
	hw, err := net.ParseMAC(value)
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 || hw.String() == "00:00:00:00:00:00" {
		return "", networkError("mac_invalid", err)
	}
	return hw.String(), nil
}

func MainNetworkMAC(command string) (string, error) {
	args, err := ShellArgs(command)
	if err != nil {
		return "", err
	}
	main, err := findMainNetwork(args)
	if err != nil {
		return "", err
	}
	value := qemuField(main.device, "mac")
	if value == "" || value == "\x00duplicate" {
		return "", networkError("args_mac_missing", nil)
	}
	return value, nil
}

// PacketBridgeUnixTokens 为参数归属账本构造桥接主网卡的 AF_UNIX QEMU 参数片段，不再复制固化上游设备行。
func PacketBridgeUnixTokens(mac, socketPath string) ([]string, error) {
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 {
		return nil, networkError("mac_invalid", err)
	}
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return nil, networkError("packet_loopback", nil)
	}
	netdevVal := fmt.Sprintf("stream,id=%s,server=off,addr.type=unix,addr.path=%s,reconnect-ms=1000", PacketBridgeID, EscapeQEMUOptPath(socketPath))
	if strings.ContainsAny(netdevVal, " \t") {
		netdevVal = `"` + strings.ReplaceAll(netdevVal, `"`, `\"`) + `"`
	}
	return []string{
		"-netdev", netdevVal,
		"-device", fmt.Sprintf("virtio-net-pci,netdev=%s,id=net0,mac=%s,addr=0x3", PacketBridgeID, strings.ToLower(hw.String())),
	}, nil
}
