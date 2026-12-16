package app

import (
	"encoding/json"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/plugin"
)

// linuxPluginTextSwaps rewrites Windows-specific built-in plugin descriptions
// before they reach the frontend. Plugin metadata is stored as localized
// strings rather than i18n keys, so the frontend text layer cannot adapt it.
var linuxPluginTextSwaps = [...][2]string{
	{"在 Windows 和 macOS 之间同步复制", "在 Linux 和 macOS 之间同步复制"},
	{"between Windows and macOS", "between Linux and macOS"},
	{"从 macOS 粘贴到 Windows", "从 macOS 粘贴到 Linux"},
	{"from macOS to Windows", "from macOS to Linux"},
	{"用 Windows 输入法直接向虚拟机输入文字", "用宿主输入法直接向虚拟机输入文字"},
	{"with the Windows IME", "with the host IME"},
	{"在 Windows 桌面上显示和操作", "在 Linux 桌面上显示和操作"},
	{"a separate Windows window", "a separate Linux window"},
	{"通过 Npcap 为虚拟机提供", "通过内核网桥为虚拟机提供"},
	{"via Npcap", "via the kernel bridge"},
	{"Npcap 网络桥接", "内核网络桥接"},
	{"Npcap Network Bridge", "Kernel Network Bridge"},
	{"Windows 账户", "宿主账户"},
	{"Windows user", "host user"},
	{"Windows", "Linux"},
}

// linuxizePluginInfos returns a copy with Linux-appropriate wording. On other
// platforms the original slice is returned unchanged.
// linuxizeForHost applies the same wording rewrite to any JSON-serializable
// payload (market results, plugin scan reports, single plugin info).
func linuxizeForHost[T any](value T) T {
	if runtime.GOOS != "linux" {
		return value
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return value
	}
	text := string(raw)
	for _, swap := range linuxPluginTextSwaps {
		text = strings.ReplaceAll(text, swap[0], swap[1])
	}
	var out T
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return value
	}
	return out
}

func linuxizePluginInfos(infos []plugin.PluginInfo) []plugin.PluginInfo {
	if runtime.GOOS != "linux" || len(infos) == 0 {
		return infos
	}
	raw, err := json.Marshal(infos)
	if err != nil {
		return infos
	}
	text := string(raw)
	for _, swap := range linuxPluginTextSwaps {
		text = strings.ReplaceAll(text, swap[0], swap[1])
	}
	var out []plugin.PluginInfo
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return infos
	}
	return out
}
