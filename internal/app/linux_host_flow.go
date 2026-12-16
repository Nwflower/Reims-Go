package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// LinuxHostStatus is the Linux-specific host readiness view. These are the
// knobs that actually matter for reims-vgpu on KVM, replacing the Windows
// WHPX/Npcap/Defender rows in the UI.
type LinuxHostStatus struct {
	IsLinux         bool     `json:"is_linux"`
	KVM             bool     `json:"kvm"`
	UDMABuf         bool     `json:"udmabuf"`
	TUN             bool     `json:"tun"`
	MaxMapCount     int64    `json:"max_map_count"`
	VulkanICDs      []string `json:"vulkan_icds"`
	ReimsCtlPath    string   `json:"reims_ctl_path"`
	QemuPath        string   `json:"qemu_path"`
	DoctorAvailable bool     `json:"doctor_available"`
}

// GetLinuxHostStatus reports the Linux virtualization prerequisites read
// directly from /dev and /proc. It is safe to call from any platform; on
// non-Linux hosts only IsLinux is false.
func (a *App) GetLinuxHostStatus() LinuxHostStatus {
	status := LinuxHostStatus{IsLinux: runtime.GOOS == "linux", VulkanICDs: []string{}}
	if !status.IsLinux {
		return status
	}
	status.KVM = linuxDeviceExists("/dev/kvm")
	status.UDMABuf = linuxDeviceExists("/dev/udmabuf")
	status.TUN = linuxDeviceExists("/dev/net/tun")
	if raw, err := os.ReadFile("/proc/sys/vm/max_map_count"); err == nil {
		if n, convErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); convErr == nil {
			status.MaxMapCount = n
		}
	}
	status.VulkanICDs = linuxVulkanICDs()
	if c, err := a.client(); err == nil && c != nil {
		status.ReimsCtlPath = c.Binary
		status.DoctorAvailable = c.Binary != ""
	}
	cfg := a.runtimeConfig()
	if active, err := rt.ResolveActive(&cfg); err == nil && active != nil {
		status.QemuPath = active.QemuPath()
	}
	return status
}

// RunLinuxDoctor executes `reims-ctl doctor` with the same environment the
// GUI uses to start VMs, and returns its combined output.
func (a *App) RunLinuxDoctor() (string, error) {
	if runtime.GOOS != "linux" {
		return "", errors.New("host self-check is Linux-only")
	}
	c, err := a.client()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(a.baseCtx(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Binary, "doctor")
	cmd.Env = c.Env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return strings.TrimSpace(out.String()), err
	}
	return strings.TrimSpace(out.String()), nil
}

func linuxDeviceExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && (st.Mode()&os.ModeDevice) != 0
}

func linuxVulkanICDs() []string {
	out := []string{}
	for _, dir := range []string{"/usr/share/vulkan/icd.d", "/etc/vulkan/icd.d"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
				continue
			}
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	return out
}
