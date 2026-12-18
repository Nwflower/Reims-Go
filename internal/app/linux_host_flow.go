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

// linuxDoctorArm64Note explains the one doctor check that is irrelevant to the
// Linux/KVM + Windows guest setup this port targets. Upstream counts the arm64
// macOS guest bundle as a requirement on every x86-64 host, but a Windows VM on
// KVM never touches Ambrosia or its kexts.
const linuxDoctorArm64Note = `
--- Linux 移植版自检解读 ---
「arm64 bundle」仅用于 arm64 macOS guest（Ambrosia + kexts），当前 Linux/KVM + Windows guest 场景不涉及，可忽略。
如需运行 arm64 macOS guest，请安装 clang 后执行 reims-ctl update。
其他 FAIL 项（如有）仍会影响对应功能，请按输出中的提示处理。`

// annotateLinuxDoctorReport appends platform context when doctor failed only
// because it could not find the arm64 macOS guest bundle.
func annotateLinuxDoctorReport(report string) string {
	arm64Failed := false
	for _, l := range strings.Split(report, "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "FAIL") && strings.Contains(t, "arm64 bundle") {
			arm64Failed = true
			break
		}
	}
	if !arm64Failed || strings.Contains(report, "Linux 移植版自检解读") {
		return report
	}
	return strings.TrimRight(report, "\n") + "\n" + linuxDoctorArm64Note
}

// RunLinuxDoctor executes `reims-ctl doctor` with the same environment the
// GUI uses to start VMs, and returns its combined output. A non-zero exit from
// doctor means some checks failed; that is a result to display, not an error to
// throw at the caller (a Wails binding turns a Go error into a JS exception,
// which previously hid the whole report behind "exit status 1").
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
	err = cmd.Run()
	report := annotateLinuxDoctorReport(strings.TrimSpace(out.String()))
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// doctor ran to completion; its report is the useful result.
			return report, nil
		}
		// Could not actually run doctor (missing binary, timeout, ...).
		return "", err
	}
	return report, nil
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
