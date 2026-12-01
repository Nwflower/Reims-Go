package reims

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
)

// ShellArgs 按上游 shlex 规则拆分参数，也支持 command 输出的注释与续行。
// 完整命令可能包含 OSK，调用方不得记录输入或错误参数。
func ShellArgs(s string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote byte
	started := false
	flush := func() {
		if started {
			args = append(args, word.String())
			word.Reset()
			started = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '\n' {
				i++
				continue
			}
			if quote == 0 || strings.ContainsRune("\"\\$`", rune(next)) {
				word.WriteByte(next)
				started = true
				i++
				continue
			}
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			started = true
			continue
		}
		if c == '#' && !started {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if strings.ContainsRune(" \t\r\n", rune(c)) {
			flush()
			continue
		}
		if c == '\\' && i == len(s)-1 {
			return nil, fmt.Errorf("网络参数以未完成的转义结尾")
		}
		word.WriteByte(c)
		started = true
	}
	if quote != 0 {
		return nil, fmt.Errorf("网络参数引号不完整")
	}
	flush()
	return args, nil
}

func JoinShellArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		if arg != "" && !strings.ContainsAny(arg, " \t\r\n'\"\\#$`;|&()<>") {
			quoted[i] = arg
		} else {
			quoted[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
		}
	}
	return strings.Join(quoted, " ")
}

func qemuFields(s string) []string {
	return strings.Split(strings.ReplaceAll(s, ",,", "\x00"), ",")
}

func qemuField(s, key string) string {
	var value string
	for _, part := range qemuFields(s) {
		if strings.HasPrefix(part, key+"=") {
			if value != "" {
				return "\x00duplicate"
			}
			value = strings.ReplaceAll(strings.TrimPrefix(part, key+"="), "\x00", ",")
		}
	}
	return value
}

type mainNetwork struct {
	backend, device   string
	backends, devices int
}

func isMainNetworkID(id string) bool { return id == "net0" || id == "reimsbridge0" }

func setQEMUField(value, key, replacement string) string {
	parts := qemuFields(value)
	for i, part := range parts {
		if strings.HasPrefix(part, key+"=") {
			parts[i] = key + "=" + replacement
		}
		parts[i] = strings.ReplaceAll(parts[i], "\x00", ",,")
	}
	return strings.Join(parts, ",")
}

func findMainNetwork(args []string) (mainNetwork, error) {
	var n mainNetwork
	for i := 0; i < len(args); i++ {
		arg := args[i]
		// 上游关闭内置网络时用 none 抑制 QEMU 默认网卡，不影响显式 TAP。
		if (arg == "-nic" || arg == "-net") && i+1 < len(args) && args[i+1] == "none" {
			i++
			continue
		}
		for _, option := range []string{"-nic", "-net", "-readconfig"} {
			if arg == option || strings.HasPrefix(arg, option+"=") {
				return n, fmt.Errorf("存在其他网络配置入口，需先整理自定义网络参数")
			}
		}
		if strings.HasPrefix(arg, "-netdev=") || strings.HasPrefix(arg, "-device=") {
			return n, fmt.Errorf("网络选项需使用独立的选项和值")
		}
		if arg != "-netdev" && arg != "-device" {
			continue
		}
		if i+1 >= len(args) {
			return n, fmt.Errorf("网络参数缺少值")
		}
		value := args[i+1]
		if qemuField(value, "id") == "\x00duplicate" || qemuField(value, "netdev") == "\x00duplicate" {
			return n, fmt.Errorf("网络参数包含重复字段")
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
		return n, fmt.Errorf("主网络 net0 重复，已停止修改")
	}
	return n, nil
}

// NetworkMode 根据实际配置识别旧脚本创建的 TAP，不依赖新增的状态文件。
func NetworkMode(enabled bool, extra string) (mode, tap string) {
	args, err := ShellArgs(extra)
	if err != nil {
		return "custom", ""
	}
	n, err := findMainNetwork(args)
	if err != nil || (enabled && (n.backends > 0 || n.devices > 0)) {
		return "custom", ""
	}
	if n.backends == 1 && n.devices == 1 && strings.HasPrefix(n.backend, "tap,") {
		tap = qemuField(n.backend, "ifname")
		if tap != "" && tap != "\x00duplicate" {
			return "bridge", tap
		}
	}
	if n.backends == 1 && n.devices == 1 && packetBackendPort(n.backend) > 0 && qemuField(n.device, "netdev") == "reimsbridge0" {
		return "bridge", ""
	}
	if n.backends > 0 || n.devices > 0 {
		return "custom", ""
	}
	if enabled {
		return "nat", ""
	}
	return "off", ""
}

// BuildNetworkExtra 只替换 net0；保留其他网卡、设备与用户参数。
func BuildNetworkExtra(extra, generated, mode, tap string) (string, error) {
	if mode != "bridge" {
		extra = StripGuestToolsNetworkArgs(extra)
	}
	args, err := ShellArgs(extra)
	if err != nil {
		return "", err
	}
	n, err := findMainNetwork(args)
	if err != nil {
		return "", err
	}
	if mode != "bridge" && mode != "nat" && mode != "off" {
		return "", fmt.Errorf("不支持的网络模式")
	}
	device := n.device
	if mode == "bridge" {
		if tap == "" || strings.ContainsAny(tap, ",\r\n\x00") {
			return "", fmt.Errorf("TAP 名称无效")
		}
		all, err := ShellArgs(generated)
		if err != nil {
			return "", err
		}
		actual, err := findMainNetwork(all)
		if err != nil {
			return "", err
		}
		if actual.backends != 1 || actual.devices != 1 {
			return "", fmt.Errorf("无法唯一识别虚拟机主网卡；先开启 NAT 并保存，再切换桥接")
		}
		device = setQEMUField(actual.device, "netdev", "net0")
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
					return "", fmt.Errorf("存在自定义主网络属性覆盖，已停止修改")
				}
				i++
				continue
			}
		}
		clean = append(clean, arg)
	}
	if mode == "bridge" {
		clean = append(clean, "-netdev", "tap,id=net0,ifname="+strings.ReplaceAll(tap, ",", ",,"), "-device", device)
	}
	return JoinShellArgs(clean), nil
}

// CommandText 仅用于内存中的网络验证，禁止输出完整命令。
func (c *Client) CommandText(ctx context.Context, name string) (string, error) {
	var out, stderr bytes.Buffer
	if err := c.run(ctx, &out, &stderr, "command", name); err != nil {
		return "", fmt.Errorf("无法读取虚拟机生成的网络参数")
	}
	return out.String(), nil
}

func VerifyNetworkCommand(command, mode, tap string) error {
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
		if mode == "bridge" && tap == "" && packetBackendPort(n.backend) > 0 && qemuField(n.device, "netdev") == "reimsbridge0" {
			return nil
		}
		if mode == "bridge" && strings.HasPrefix(n.backend, "tap,") && qemuField(n.backend, "ifname") == tap {
			return nil
		}
		if mode == "nat" && strings.HasPrefix(n.backend, "user,") {
			return nil
		}
	}
	return fmt.Errorf("生成的主网络参数与所选模式不符")
}

func packetBackendPort(backend string) int {
	if !strings.HasPrefix(backend, "stream,") || qemuField(backend, "id") != "reimsbridge0" || qemuField(backend, "server") != "off" || qemuField(backend, "addr.type") != "inet" || qemuField(backend, "addr.host") != "127.0.0.1" {
		return 0
	}
	port, err := strconv.Atoi(qemuField(backend, "addr.port"))
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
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
		return "", fmt.Errorf("未识别到主网卡身份")
	}
	return value, nil
}

func BuildPacketBridgeExtra(extra, generated string, port int) (string, error) {
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("独立出口通道端口无效")
	}
	base, err := BuildNetworkExtra(extra, generated, "bridge", "Reims-placeholder")
	if err != nil {
		return "", err
	}
	args, err := ShellArgs(base)
	if err != nil {
		return "", err
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-netdev" && qemuField(args[i+1], "id") == "net0" {
			args[i+1] = fmt.Sprintf("stream,id=reimsbridge0,server=off,addr.type=inet,addr.host=127.0.0.1,addr.port=%d,reconnect-ms=1000", port)
			i++
		} else if args[i] == "-device" && qemuField(args[i+1], "netdev") == "net0" {
			args[i+1] = setQEMUField(args[i+1], "netdev", "reimsbridge0")
			i++
		}
	}
	return JoinShellArgs(args), nil
}
