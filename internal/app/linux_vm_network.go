package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Linux VM display/network configuration helpers, plus the dedicated network
// settings call used by the Linux VM detail page's inspector.

var linuxResolutionRe = regexp.MustCompile(`^(\d{2,5})x(\d{2,5})$`)

// parseLinuxResolution returns a usable WxH for the QEMU VGA device, falling
// back to 1280x720 when the value is empty or out of range.
func parseLinuxResolution(raw string) (int, int) {
	width, height := 1280, 720
	m := linuxResolutionRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return width, height
	}
	w, errW := strconv.Atoi(m[1])
	h, errH := strconv.Atoi(m[2])
	if errW != nil || errH != nil || w < 320 || h < 200 || w > 7680 || h > 4320 {
		return width, height
	}
	return w, h
}

func validLinuxResolution(raw string) bool {
	m := linuxResolutionRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return false
	}
	w, errW := strconv.Atoi(m[1])
	h, errH := strconv.Atoi(m[2])
	if errW != nil || errH != nil {
		return false
	}
	return w >= 320 && w <= 7680 && h >= 200 && h <= 4320
}

func normalizeLinuxNetworkMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off":
		return "off"
	case "bridge":
		return "bridge"
	default:
		return "nat"
	}
}

// LinuxVMNetworkSettings is the Linux VM's network configuration plus the
// host bridges it can attach to.
type LinuxVMNetworkSettings struct {
	Mode    string   `json:"mode"`
	Bridge  string   `json:"bridge,omitempty"`
	Bridges []string `json:"bridges,omitempty"`
	Running bool     `json:"running"`
}

// listHostBridges returns host network interfaces that are Linux bridges
// (a "bridge" directory under /sys/class/net/<iface>).
func listHostBridges() []string {
	entries, err := os.ReadDir("/sys/class/net")
	if err != nil {
		return nil
	}
	bridges := make([]string, 0)
	for _, entry := range entries {
		name := entry.Name()
		if name == "lo" {
			continue
		}
		if st, err := os.Stat(filepath.Join("/sys/class/net", name, "bridge")); err == nil && st.IsDir() {
			bridges = append(bridges, name)
		}
	}
	sort.Strings(bridges)
	return bridges
}

// GetLinuxVMNetwork returns a Linux VM's network settings and the host's
// available bridges.
func (a *App) GetLinuxVMNetwork(name string) (LinuxVMNetworkSettings, error) {
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return LinuxVMNetworkSettings{}, err
	}
	return LinuxVMNetworkSettings{
		Mode:    normalizeLinuxNetworkMode(conf.NetworkMode),
		Bridge:  conf.Bridge,
		Bridges: listHostBridges(),
		Running: a.linuxVMRunning(vmDir),
	}, nil
}

// ApplyLinuxVMNetwork stores a Linux VM's network mode (nat/off/bridge) and
// optional host bridge. The change takes effect at the VM's next start.
func (a *App) ApplyLinuxVMNetwork(name, mode, bridge string) (LinuxVMNetworkSettings, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return LinuxVMNetworkSettings{}, err
	}
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return LinuxVMNetworkSettings{}, err
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	bridge = strings.TrimSpace(bridge)
	switch mode {
	case "off", "nat":
		bridge = ""
	case "bridge":
		if bridge == "" {
			return LinuxVMNetworkSettings{}, fmt.Errorf("请选择宿主机网桥")
		}
		found := false
		for _, candidate := range listHostBridges() {
			if candidate == bridge {
				found = true
				break
			}
		}
		if !found {
			return LinuxVMNetworkSettings{}, fmt.Errorf("宿主机未找到网桥: %s", bridge)
		}
	default:
		return LinuxVMNetworkSettings{}, fmt.Errorf("未知的网络模式: %s", mode)
	}
	changed := normalizeLinuxNetworkMode(conf.NetworkMode) != mode || conf.Bridge != bridge
	if changed {
		conf.NetworkMode = mode
		conf.Bridge = bridge
		data, err := json.MarshalIndent(conf, "", "  ")
		if err != nil {
			return LinuxVMNetworkSettings{}, err
		}
		if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
			return LinuxVMNetworkSettings{}, err
		}
		a.emitLog("linux-vm", fmt.Sprintf("Updated Linux VM %s network: %s", name, mode))
		a.wakePoll()
		a.emitStateChanged()
	}
	return LinuxVMNetworkSettings{
		Mode:    mode,
		Bridge:  bridge,
		Bridges: listHostBridges(),
		Running: a.linuxVMRunning(vmDir),
	}, nil
}

// forceStopLinuxVM kills the QEMU process with SIGKILL immediately.
func (a *App) forceStopLinuxVM(name string) error {
	vmDir, _, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	pidFile := filepath.Join(vmDir, "qemu.pid")
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return nil
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil || pid <= 0 {
		_ = os.Remove(pidFile)
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("强制停止 Linux 虚拟机失败: %w", err)
	}
	for i := 0; i < 30; i++ {
		if a.checkProcess(pid) != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = os.Remove(pidFile)
	_ = os.Remove(filepath.Join(vmDir, "qmp.sock"))
	_ = os.Remove(filepath.Join(vmDir, "console.json"))
	a.emitLog("linux-vm", "Force stopped Linux VM "+name)
	a.wakePoll()
	a.emitStateChanged()
	return nil
}
