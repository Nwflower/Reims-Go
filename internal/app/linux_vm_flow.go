package app

// Linux guest VMs for the Linux port: built-in distro ISOs (served by China
// mirrors) or a user-picked local ISO, run with host QEMU/KVM in a GTK window.
// Each VM lives under <data>/reims-ctl/vms/<name>/ with a linux-vm.json marker,
// a qcow2 system disk and logs, mirroring the Windows VM flow.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// LinuxVMImage is one entry in the built-in Linux distro catalog.
type LinuxVMImage struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Arch     string `json:"arch"`
	Filename string `json:"filename"`
	Size     string `json:"size"`
	URL      string `json:"url,omitempty"`
	Cached   bool   `json:"cached"`
	Path     string `json:"path,omitempty"`
}

type LinuxVMInfo struct {
	Name        string `json:"name"`
	Image       string `json:"image"`
	ImageName   string `json:"image_name,omitempty"`
	ISO         string `json:"iso,omitempty"`
	Installed   bool   `json:"installed"`
	CPUs        int    `json:"cpus"`
	MemoryMiB   int    `json:"memory_mib"`
	DiskGB      int    `json:"disk_gib"`
	DiskPath    string `json:"disk_path,omitempty"`
	DiskBytes   int64  `json:"disk_bytes,omitempty"`
	Directory   string `json:"directory,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	PID         int    `json:"pid,omitempty"`
	Accel       string `json:"accel,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	Displays    int    `json:"displays,omitempty"`
	NetworkMode string `json:"network_mode,omitempty"`
	Bridge      string `json:"bridge,omitempty"`
	VNCPort     int    `json:"vnc_port,omitempty"`
	VNCWSPort   int    `json:"vnc_ws_port,omitempty"`
	Running     bool   `json:"running"`
}

// linuxVMConsole is written next to qemu.pid when a Linux VM starts so the UI
// can embed the VM display via QEMU's VNC websocket server.
type linuxVMConsole struct {
	VNCDisplay int `json:"vnc_display"`
	VNCPort    int `json:"vnc_port"`
	WSPort     int `json:"ws_port"`
	PID        int `json:"pid,omitempty"`
}

type linuxVMConfig struct {
	Image       string `json:"image"`
	ISO         string `json:"iso,omitempty"`
	Installed   bool   `json:"installed"`
	CPUs        int    `json:"cpus"`
	MemoryMiB   int    `json:"memory_mib"`
	DiskGB      int    `json:"disk_gib"`
	Resolution  string `json:"resolution,omitempty"`
	Displays    int    `json:"displays,omitempty"`
	NetworkMode string `json:"network_mode,omitempty"`
	Bridge      string `json:"bridge,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// linuxLocalImageID marks a VM whose install media is a user-picked local ISO
// instead of one of the built-in catalog entries.
const linuxLocalImageID = "local-iso"

// linuxDefaultResolution is the VGA mode used when a VM has no resolution set.
const linuxDefaultResolution = "1280x720"

func builtinLinuxImages() []LinuxVMImage {
	return []LinuxVMImage{
		{
			ID:       "ubuntu-24.04.4-desktop-amd64",
			Name:     "Ubuntu 24.04.4 Desktop",
			Version:  "24.04.4 LTS",
			Arch:     "x86_64",
			Filename: "ubuntu-24.04.4-desktop-amd64.iso",
			Size:     "6.2 GiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/ubuntu-releases/24.04.4/ubuntu-24.04.4-desktop-amd64.iso",
		},
		{
			ID:       "ubuntu-24.04.3-live-server-amd64",
			Name:     "Ubuntu 24.04.3 Server",
			Version:  "24.04.3 LTS",
			Arch:     "x86_64",
			Filename: "ubuntu-24.04.3-live-server-amd64.iso",
			Size:     "3.1 GiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/ubuntu-releases/24.04.3/ubuntu-24.04.3-live-server-amd64.iso",
		},
		{
			ID:       "debian-13.8.0-netinst-amd64",
			Name:     "Debian 13.8 netinst",
			Version:  "13.8",
			Arch:     "x86_64",
			Filename: "debian-13.8.0-amd64-netinst.iso",
			Size:     "758 MiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/debian-cd/13.8.0/amd64/iso-cd/debian-13.8.0-amd64-netinst.iso",
		},
		{
			ID:       "alpine-3.25.1-standard-x86_64",
			Name:     "Alpine Linux 3.25.1",
			Version:  "3.25.1",
			Arch:     "x86_64",
			Filename: "alpine-standard-3.25.1-x86_64.iso",
			Size:     "378 MiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/alpine/v3.25/releases/x86_64/alpine-standard-3.25.1-x86_64.iso",
		},
	}
}

func linuxImageByID(id string) (LinuxVMImage, bool) {
	for _, image := range builtinLinuxImages() {
		if image.ID == id {
			return image, true
		}
	}
	return LinuxVMImage{}, false
}

func linuxISOPath(cfg config.Config, image LinuxVMImage) string {
	return filepath.Join(cfg.DataRoot, "downloads", "linux", image.Filename)
}

// linuxImageURLs returns the primary URL plus a mirror on the other China
// university mirror for retries.
func linuxImageURLs(image LinuxVMImage) []string {
	urls := []string{image.URL}
	switch {
	case strings.Contains(image.URL, "mirrors.tuna.tsinghua.edu.cn"):
		urls = append(urls, strings.Replace(image.URL, "mirrors.tuna.tsinghua.edu.cn", "mirrors.ustc.edu.cn", 1))
	case strings.Contains(image.URL, "mirrors.ustc.edu.cn"):
		urls = append(urls, strings.Replace(image.URL, "mirrors.ustc.edu.cn", "mirrors.tuna.tsinghua.edu.cn", 1))
	}
	return urls
}

// ListLinuxVMImages returns the built-in distro catalog annotated with whether
// each ISO is already cached under <data>/downloads/linux.
func (a *App) ListLinuxVMImages() []LinuxVMImage {
	cfg := a.runtimeConfig()
	images := builtinLinuxImages()
	for i := range images {
		path := linuxISOPath(cfg, images[i])
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			images[i].Cached = true
			images[i].Path = path
		}
	}
	return images
}

// DownloadLinuxVMImage starts (or resumes) downloading a built-in Linux ISO in
// the background and returns the task id.
func (a *App) DownloadLinuxVMImage(id string) (string, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	image, ok := linuxImageByID(strings.TrimSpace(id))
	if !ok {
		return "", fmt.Errorf("未知的 Linux 镜像: %s", id)
	}
	cfg := a.runtimeConfig()
	dir := filepath.Join(cfg.DataRoot, "downloads", "linux")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, image.Filename)
	if info, err := os.Stat(dest); err == nil && info.Size() > 0 {
		return "", nil
	}
	partial := dest + ".part"

	a.ensureTaskEmitter()
	ctx, cancel := context.WithCancel(context.Background())
	taskID := a.tasks.mgr.startWithInstaller("linux-image-download", image.Name, "", "linux-image", image.ID, "downloading", cancel)

	go func() {
		defer cancel()
		err := a.downloadLinuxISO(ctx, image, partial, dest, taskID)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				a.emitLog("linux-image", "Linux ISO download paused; click Download again to resume")
			} else {
				a.emitLog("linux-image", "Linux ISO download failed: "+err.Error())
			}
			a.tasks.mgr.finish(taskID, "", err)
			return
		}
		a.emitLog("linux-image", "Linux ISO ready: "+dest)
		a.tasks.mgr.finish(taskID, dest, nil)
	}()
	return taskID, nil
}

func (a *App) downloadLinuxISO(ctx context.Context, image LinuxVMImage, partial, dest, taskID string) error {
	const maxAttempts = 12
	urls := linuxImageURLs(image)
	client := &http.Client{Timeout: 0}
	buf := make([]byte, 1<<20)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		url := urls[attempt%len(urls)]
		var done int64
		if info, err := os.Stat(partial); err == nil {
			done = info.Size()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if done > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", done))
		}
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt == maxAttempts-1 {
				return err
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && done > 0 {
			_ = resp.Body.Close()
			_ = os.Remove(partial)
			a.tasks.mgr.update(taskID, host.Update{Kind: host.KindStep, Step: "restarting download", Percent: -1})
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			status := resp.Status
			_ = resp.Body.Close()
			if attempt == maxAttempts-1 {
				return fmt.Errorf("下载失败: HTTP %s", status)
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		if resp.StatusCode == http.StatusOK && done > 0 {
			done = 0
		}
		total := resp.ContentLength + done
		flags := os.O_CREATE | os.O_WRONLY
		if done > 0 {
			flags |= os.O_APPEND
		} else {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(partial, flags, 0o644)
		if err != nil {
			_ = resp.Body.Close()
			return err
		}
		var readErr error
		completed := false
		last := time.Time{}
		for {
			n, err := io.ReadFull(resp.Body, buf)
			if n > 0 {
				if _, werr := f.Write(buf[:n]); werr != nil {
					readErr = werr
					break
				}
				done += int64(n)
				if time.Since(last) >= 200*time.Millisecond {
					last = time.Now()
					pct := float64(0)
					if total > 0 {
						pct = float64(done) * 100 / float64(total)
					}
					a.tasks.mgr.update(taskID, host.Update{
						Kind: host.KindProgress, Step: "downloading " + image.Name,
						Done: done, Total: total, Percent: pct,
					})
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					completed = true
				} else {
					readErr = err
				}
				break
			}
		}
		_ = resp.Body.Close()
		if serr := f.Sync(); serr != nil && readErr == nil {
			readErr = serr
		}
		if cerr := f.Close(); cerr != nil && readErr == nil {
			readErr = cerr
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if attempt == maxAttempts-1 {
				return readErr
			}
			a.tasks.mgr.update(taskID, host.Update{Kind: host.KindStep, Step: "retrying download", Done: done, Total: total, Percent: -1})
			time.Sleep(time.Duration(attempt+1) * time.Second)
			continue
		}
		if completed {
			return os.Rename(partial, dest)
		}
	}
	return fmt.Errorf("download did not complete")
}

// DeleteLinuxVMImage removes a cached built-in Linux ISO.
func (a *App) DeleteLinuxVMImage(id string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	image, ok := linuxImageByID(strings.TrimSpace(id))
	if !ok {
		return fmt.Errorf("未知的 Linux 镜像: %s", id)
	}
	cfg := a.runtimeConfig()
	path := linuxISOPath(cfg, image)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(path + ".part")
	return nil
}

// ListLinuxVMs returns every created Linux VM with its running state.
func (a *App) ListLinuxVMs() []LinuxVMInfo {
	cfg := a.runtimeConfig()
	root := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := make([]LinuxVMInfo, 0)
	accel := "TCG"
	if host.ProbeKVM() == host.KVMReady {
		accel = "KVM"
	}
	for _, entry := range entries {
		if !entry.IsDir() || !windowsVMNameRe.MatchString(entry.Name()) {
			continue
		}
		vmDir := filepath.Join(root, entry.Name())
		data, err := os.ReadFile(filepath.Join(vmDir, "linux-vm.json"))
		if err != nil {
			continue
		}
		var conf linuxVMConfig
		if json.Unmarshal(data, &conf) != nil {
			continue
		}
		a.ensureLinuxVMListed(cfg, vmDir, entry.Name(), conf)
		resolution := strings.TrimSpace(conf.Resolution)
		if resolution == "" {
			resolution = linuxDefaultResolution
		}
		displays := conf.Displays
		if displays < 1 || displays > 4 {
			displays = 1
		}
		info := LinuxVMInfo{
			Name: entry.Name(), Image: conf.Image, ImageName: linuxVMImageName(conf),
			ISO: conf.ISO, Installed: conf.Installed,
			CPUs: conf.CPUs, MemoryMiB: conf.MemoryMiB, DiskGB: conf.DiskGB,
			DiskPath:  filepath.Join(vmDir, "disk.qcow2"),
			Directory: vmDir, CreatedAt: conf.CreatedAt, Accel: accel,
			Resolution: resolution, Displays: displays,
			NetworkMode: normalizeLinuxNetworkMode(conf.NetworkMode), Bridge: conf.Bridge,
		}
		if st, err := os.Stat(info.DiskPath); err == nil {
			info.DiskBytes = st.Size()
		}
		if pid := a.linuxVMPID(vmDir); pid > 0 {
			info.PID = pid
			info.Running = true
			if raw, err := os.ReadFile(filepath.Join(vmDir, "console.json")); err == nil {
				var console linuxVMConsole
				if json.Unmarshal(raw, &console) == nil && console.WSPort > 0 {
					info.VNCPort = console.VNCPort
					info.VNCWSPort = console.WSPort
				}
			}
		}
		out = append(out, info)
	}
	return out
}

// linuxVMImageName resolves the human-readable install media name for a VM.
func linuxVMImageName(conf linuxVMConfig) string {
	if conf.Image == linuxLocalImageID {
		if conf.ISO != "" {
			return filepath.Base(conf.ISO)
		}
		return "local ISO"
	}
	if image, ok := linuxImageByID(conf.Image); ok {
		return image.Name
	}
	return conf.Image
}

// linuxVMPID returns the live QEMU process ID of a Linux VM, or 0 when it is
// not running.
func (a *App) linuxVMPID(vmDir string) int {
	data, err := os.ReadFile(filepath.Join(vmDir, "qemu.pid"))
	if err != nil {
		return 0
	}
	var pid int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil || pid <= 0 {
		return 0
	}
	if a.checkProcess(pid) != nil {
		return 0
	}
	return pid
}

// linuxVMStatsInfo returns a lightweight VMInfo for a Linux port VM without
// going through reims-ctl, so GetVMStats stays in-process for high-rate
// telemetry polling.
func (a *App) linuxVMStatsInfo(name string) (driver.VMInfo, bool) {
	if strings.TrimSpace(name) == "" || !windowsVMNameRe.MatchString(name) {
		return driver.VMInfo{}, false
	}
	cfg := a.runtimeConfig()
	root := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", name)
	raw, err := os.ReadFile(filepath.Join(root, "linux-vm.json"))
	if err != nil {
		return driver.VMInfo{}, false
	}
	info := driver.VMInfo{
		Name: name, DriverID: driver.BuiltinReimsMacOSDriverID,
		Directory: root, State: "stopped",
		Capabilities: []string{driver.CapQMP},
		DiskPath:     filepath.Join(root, "disk.qcow2"),
	}
	var conf linuxVMConfig
	if json.Unmarshal(raw, &conf) == nil {
		info.CPUs = conf.CPUs
		info.Memory = fmt.Sprintf("%dG", conf.MemoryMiB/1024)
	}
	if pid := a.linuxVMPID(root); pid > 0 {
		info.State = "running"
		p := pid
		info.PID = &p
	}
	return info, true
}

// ensureLinuxVMListed writes the reims-ctl vm.toml and registers the VM when
// missing, so Linux VMs (including ones created by older builds) show up in
// the host's main VM list.
func (a *App) ensureLinuxVMListed(cfg config.Config, vmDir, name string, conf linuxVMConfig) {
	if _, err := os.Stat(filepath.Join(vmDir, "vm.toml")); err != nil {
		cpus, mem := conf.CPUs, conf.MemoryMiB
		if cpus < 1 {
			cpus = 2
		}
		if mem < 256 {
			mem = 2048
		}
		_ = os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(linuxVMTOML(name, cpus, mem, conf.Resolution)), 0o644)
	}
	_, _ = reims.RegisterVMDirectory(cfg.DataRoot, vmDir)
}

func (a *App) linuxVMRunning(vmDir string) bool {
	return a.linuxVMPID(vmDir) > 0
}

// CreateLinuxVM creates a Linux VM directory, qcow2 system disk and config
// marker. imageID selects a built-in catalog ISO (already downloaded); when
// isoPath is set the VM installs from that local ISO instead.
func (a *App) CreateLinuxVM(name, imageID, isoPath string, cpus, memoryMiB, diskGB int) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if !windowsVMNameRe.MatchString(name) {
		return fmt.Errorf("虚拟机名称不合法，只允许字母、数字、点、下划线和连字符")
	}
	cfg := a.runtimeConfig()
	imageID = strings.TrimSpace(imageID)
	localISO := strings.TrimSpace(isoPath)
	var iso string
	switch {
	case localISO != "":
		abs, err := filepath.Abs(localISO)
		if err != nil {
			return err
		}
		st, err := os.Stat(abs)
		if err != nil {
			return fmt.Errorf("找不到本地 ISO 镜像: %s", abs)
		}
		if st.IsDir() || st.Size() <= 0 {
			return fmt.Errorf("本地 ISO 镜像无效: %s", abs)
		}
		if !strings.HasSuffix(strings.ToLower(abs), ".iso") {
			return fmt.Errorf("请选择 .iso 镜像文件: %s", abs)
		}
		iso = abs
		imageID = linuxLocalImageID
	default:
		image, ok := linuxImageByID(imageID)
		if !ok {
			return fmt.Errorf("未知的 Linux 镜像: %s", imageID)
		}
		path := linuxISOPath(cfg, image)
		if st, err := os.Stat(path); err != nil || st.Size() <= 0 {
			return fmt.Errorf("镜像尚未下载完成: %s", image.Name)
		}
		iso = path
	}
	if cpus < 1 {
		cpus = 2
	}
	if cpus > 8 {
		cpus = 8
	}
	if memoryMiB < 512 {
		memoryMiB = 2048
	}
	if diskGB < 8 {
		diskGB = 20
	}
	vmRoot := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms")
	vmDir := filepath.Join(vmRoot, name)
	if _, err := os.Stat(vmDir); err == nil {
		return fmt.Errorf("虚拟机已存在: %s", name)
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return err
	}
	fail := func(err error) error {
		_ = os.RemoveAll(vmDir)
		return err
	}
	_, qemuImgPath := linuxQEMUPaths(a)
	if qemuImgPath == "" {
		qemuImgPath = "qemu-img"
	}
	code, out := apfsRun([]string{qemuImgPath, "create", "-f", "qcow2", filepath.Join(vmDir, "disk.qcow2"), fmt.Sprintf("%dG", diskGB)}, 5*time.Minute)
	if code != 0 {
		return fail(fmt.Errorf("创建磁盘失败: %s", strings.TrimSpace(out)))
	}
	if err := os.MkdirAll(filepath.Join(vmDir, "logs"), 0o755); err != nil {
		return fail(err)
	}
	conf := linuxVMConfig{
		Image: imageID, ISO: iso, CPUs: cpus, MemoryMiB: memoryMiB, DiskGB: diskGB,
		Resolution: linuxDefaultResolution, Displays: 1, NetworkMode: "nat",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if imageID != linuxLocalImageID {
		conf.ISO = ""
	}
	data, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		return fail(err)
	}
	// A minimal reims-ctl vm.toml makes the host's VM list (reims-ctl list)
	// know this directory as a valid VM instead of reporting it broken.
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(linuxVMTOML(name, cpus, memoryMiB, linuxDefaultResolution)), 0o644); err != nil {
		return fail(err)
	}
	if _, err := reims.RegisterVMDirectory(cfg.DataRoot, vmDir); err != nil {
		return fail(err)
	}
	a.emitLog("linux-vm", "Created Linux VM "+name)
	return nil
}

// linuxVMTOML is the reims-ctl-compatible VM descriptor for a Linux guest.
// reims-ctl only parses it to list/show the VM; booting still goes through
// startLinuxVM, which owns the real QEMU arguments.
func linuxVMTOML(name string, cpus, memoryMiB int, resolution string) string {
	if strings.TrimSpace(resolution) == "" {
		resolution = linuxDefaultResolution
	}
	return fmt.Sprintf(`name = %q
profile = "q35-x86_64"
cpus = %d
memory_mib = %d
disk = "disk.qcow2"
disk_format = "qcow2"
stop_timeout_secs = 90
graphics = "reims-vgpu"

[display]
resolution = %q
borderless = false

[gpu]

[audio]
enabled = true

[network]
enabled = true

[logs]
enabled = true
level = "info"
`, name, cpus, memoryMiB, resolution)
}

// EjectLinuxISO marks the VM as installed so later boots no longer attach the
// install ISO and boot from the system disk instead.
func (a *App) EjectLinuxISO(name string) error {
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	conf.Installed = true
	data, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		return err
	}
	a.afterLinuxVMChange()
	return nil
}

// afterLinuxVMChange nudges the host VM poller so the main VM list updates
// immediately after a Linux VM start/stop/delete/eject.
func (a *App) afterLinuxVMChange() {
	a.wakePoll()
	a.emitStateChanged()
}

// StartLinuxVM boots a created Linux VM as a headless QEMU/KVM process whose
// display is embedded in the app via VNC-over-websocket.
func (a *App) StartLinuxVM(name string) error {
	vmDir, _, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	return a.startLinuxVM(vmDir)
}

// StopLinuxVM stops a running Linux VM (SIGTERM, then SIGKILL after 10s).
func (a *App) StopLinuxVM(name string) error {
	if err := a.stopLinuxVM(name); err != nil {
		return err
	}
	a.afterLinuxVMChange()
	return nil
}

func (a *App) stopLinuxVM(name string) error {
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
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("停止 Linux 虚拟机失败: %w", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if a.checkProcess(pid) != nil {
			_ = os.Remove(pidFile)
			_ = os.Remove(filepath.Join(vmDir, "qmp.sock"))
			_ = os.Remove(filepath.Join(vmDir, "console.json"))
			a.emitLog("linux-vm", "Stopped Linux VM "+name)
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for i := 0; i < 20; i++ {
		if a.checkProcess(pid) != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = os.Remove(pidFile)
	_ = os.Remove(filepath.Join(vmDir, "qmp.sock"))
	_ = os.Remove(filepath.Join(vmDir, "console.json"))
	a.emitLog("linux-vm", "Stopped Linux VM "+name)
	return nil
}

// DeleteLinuxVM stops (if needed) and removes a Linux VM directory.
func (a *App) DeleteLinuxVM(name string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	vmDir, _, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	if a.linuxVMRunning(vmDir) {
		if err := a.StopLinuxVM(name); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(vmDir); err != nil {
		return err
	}
	_ = reims.UnregisterVMDirectory(a.runtimeConfig().DataRoot, name, vmDir)
	a.emitLog("linux-vm", "Deleted Linux VM "+name)
	a.afterLinuxVMChange()
	return nil
}

func (a *App) loadLinuxVM(name string) (string, linuxVMConfig, error) {
	var conf linuxVMConfig
	if !windowsVMNameRe.MatchString(strings.TrimSpace(name)) {
		return "", conf, fmt.Errorf("虚拟机名称不合法: %s", name)
	}
	cfg := a.runtimeConfig()
	vmDir := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", strings.TrimSpace(name))
	data, err := os.ReadFile(filepath.Join(vmDir, "linux-vm.json"))
	if err != nil {
		return "", conf, fmt.Errorf("不是 Linux 虚拟机: %s", name)
	}
	if err := json.Unmarshal(data, &conf); err != nil {
		return "", conf, err
	}
	return vmDir, conf, nil
}

func isLinuxVM(vmDir string) bool {
	_, err := os.Stat(filepath.Join(vmDir, "linux-vm.json"))
	return err == nil
}

// readLinuxVMLog returns the guest's QEMU or serial console log in full.
// Linux guests usually keep their console on tty0, so serial.log may stay
// empty; an explanatory note is returned instead of a blank panel.
func readLinuxVMLog(vmDir string, serial bool) string {
	name := "qemu.log"
	if serial {
		name = "serial.log"
	}
	data, err := os.ReadFile(filepath.Join(vmDir, "logs", name))
	text := ""
	if err == nil {
		text = strings.TrimRight(string(data), "\n")
	}
	if strings.TrimSpace(text) == "" {
		if serial {
			return "[serial] 客户机尚未向串口 (ttyS0) 输出内容。Linux 客户机默认使用图形控制台；完整 QEMU 日志与启动参数见「QEMU 日志」。"
		}
		return "[qemu] 暂无 QEMU 日志；启动虚拟机后会记录完整启动参数与 QEMU 输出。"
	}
	return text
}

// linuxQEMUPaths resolves the host QEMU binaries: prefer the reims-vgpu
// bundled release, then fall back to the system installation.
func linuxQEMUPaths(a *App) (qemuPath, qemuImgPath string) {
	if a != nil {
		qemuPath, qemuImgPath, _, _, _ = a.apfsRuntimePaths()
	}
	if qemuPath == "" {
		if p, err := exec.LookPath("qemu-system-x86_64"); err == nil {
			qemuPath = p
		}
	}
	if qemuImgPath == "" {
		if p, err := exec.LookPath("qemu-img"); err == nil {
			qemuImgPath = p
		} else if qemuPath != "" {
			qemuImgPath = filepath.Join(filepath.Dir(qemuPath), "qemu-img")
		}
	}
	return qemuPath, qemuImgPath
}

// allocateLinuxVNC picks a free VNC display number (port 5900+d) and a free
// loopback websocket port for QEMU's built-in VNC server.
func allocateLinuxVNC() (display, wsPort int, err error) {
	display = -1
	for d := 0; d < 100; d++ {
		ln, listenErr := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", 5900+d))
		if listenErr == nil {
			_ = ln.Close()
			display = d
			break
		}
	}
	if display < 0 {
		return 0, 0, fmt.Errorf("没有空闲的 VNC 端口（5900-5999 已占满）")
	}
	ln, listenErr := net.Listen("tcp", "127.0.0.1:0")
	if listenErr != nil {
		return 0, 0, listenErr
	}
	wsPort = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return display, wsPort, nil
}

func (a *App) startLinuxVM(vmDir string) error {
	confData, err := os.ReadFile(filepath.Join(vmDir, "linux-vm.json"))
	if err != nil {
		return err
	}
	var conf linuxVMConfig
	if err := json.Unmarshal(confData, &conf); err != nil {
		return err
	}
	qemuPath, _ := linuxQEMUPaths(a)
	if qemuPath == "" {
		return fmt.Errorf("找不到 qemu-system-x86_64")
	}
	if conf.CPUs < 1 {
		conf.CPUs = 2
	}
	if conf.MemoryMiB < 256 {
		conf.MemoryMiB = 2048
	}
	name := filepath.Base(vmDir)
	pidFile := filepath.Join(vmDir, "qemu.pid")
	if data, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, convErr := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); convErr == nil && pid > 0 {
			if err := a.checkProcess(pid); err == nil {
				return fmt.Errorf("Linux 虚拟机 %s 已在运行（pid %d）", name, pid)
			}
		}
		_ = os.Remove(pidFile)
	}
	iso := strings.TrimSpace(conf.ISO)
	if conf.Image != linuxLocalImageID {
		if image, ok := linuxImageByID(conf.Image); ok {
			iso = linuxISOPath(a.runtimeConfig(), image)
		}
	}
	if !conf.Installed {
		if iso == "" {
			return fmt.Errorf("未配置 Linux 安装镜像")
		}
		if st, err := os.Stat(iso); err != nil || st.IsDir() || st.Size() == 0 {
			return fmt.Errorf("找不到 Linux 安装镜像: %s", iso)
		}
	}
	if err := os.MkdirAll(filepath.Join(vmDir, "logs"), 0o755); err != nil {
		return err
	}
	qmpSock := filepath.Join(vmDir, "qmp.sock")
	_ = os.Remove(qmpSock)
	_ = os.Remove(filepath.Join(vmDir, "console.json"))

	// Embed the display in the app: QEMU runs headless and serves VNC over a
	// loopback websocket that the detail page attaches with noVNC.
	vncDisplay, vncWSPort, err := allocateLinuxVNC()
	if err != nil {
		return err
	}
	vncPort := 5900 + vncDisplay

	accel := "tcg"
	cpuArg := "max"
	if host.ProbeKVM() == host.KVMReady {
		accel = "kvm"
		cpuArg = "host"
	}
	args := []string{
		"-name", name,
		"-machine", "q35,accel=" + accel,
		"-cpu", cpuArg,
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", conf.CPUs, conf.CPUs),
		"-m", fmt.Sprintf("%dM", conf.MemoryMiB),
		"-drive", "id=disk,if=none,format=qcow2,file=" + filepath.Join(vmDir, "disk.qcow2"),
		"-device", "virtio-blk-pci,drive=disk,bootindex=1",
	}
	if !conf.Installed && iso != "" {
		args = append(args,
			"-drive", "id=cd0,if=none,format=raw,readonly=on,media=cdrom,file="+iso,
			"-device", "ide-cd,bus=ide.0,drive=cd0,bootindex=0",
		)
	}
	switch normalizeLinuxNetworkMode(conf.NetworkMode) {
	case "off":
		// no NIC
	case "bridge":
		bridge := strings.TrimSpace(conf.Bridge)
		if bridge == "" {
			return fmt.Errorf("桥接网络未选择宿主机网桥")
		}
		args = append(args,
			"-netdev", "bridge,id=net0,br="+bridge,
			"-device", "virtio-net-pci,netdev=net0",
		)
	default:
		args = append(args,
			"-netdev", "user,id=net0,ipv6=off",
			"-device", "virtio-net-pci,netdev=net0",
		)
	}
	resW, resH := parseLinuxResolution(conf.Resolution)
	displays := conf.Displays
	if displays < 1 {
		displays = 1
	}
	if displays > 4 {
		displays = 4
	}
	args = append(args,
		"-device", "qemu-xhci,id=xhci",
		"-device", "usb-kbd,id=kbd,bus=xhci.0",
		"-device", "usb-tablet,id=tablet,bus=xhci.0",
	)
	for i := 0; i < displays; i++ {
		args = append(args, "-device", fmt.Sprintf("VGA,xres=%d,yres=%d,xmax=%d,ymax=%d", resW, resH, resW, resH))
	}
	args = append(args,
		"-k", "en-us",
		"-display", "none",
		"-vnc", fmt.Sprintf("127.0.0.1:%d,websocket=%d,share=force-shared", vncDisplay, vncWSPort),
		"-serial", "file:"+filepath.Join(vmDir, "logs", "serial.log"),
		"-msg", "timestamp=on",
		"-monitor", "none",
		"-qmp", "unix:"+qmpSock+",server=on,wait=off",
		"-pidfile", pidFile,
	)
	if lf, err := os.OpenFile(filepath.Join(vmDir, "logs", "qemu.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		_, _ = fmt.Fprintf(lf, "%s linux-vm: starting %s\nQEMU: %s %s\n", time.Now().Format(time.RFC3339), name, qemuPath, strings.Join(args, " "))
		_ = lf.Close()
	}
	cmd := exec.Command(qemuPath, args...)
	env := removeEnv(os.Environ(), "REIMS_VGPU_WINDOW")
	env = setEnv(env, "REIMS_VGPU_LOG", "warn")
	if os.Getenv("DISPLAY") == "" {
		env = setEnv(env, "DISPLAY", ":0")
	}
	cmd.Env = env
	logFile, err := os.OpenFile(filepath.Join(vmDir, "logs", "qemu.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return fmt.Errorf("Linux 虚拟机启动后立即退出: %v", err)
	case <-time.After(time.Second):
	}
	console := linuxVMConsole{VNCDisplay: vncDisplay, VNCPort: vncPort, WSPort: vncWSPort, PID: cmd.Process.Pid}
	if data, marshalErr := json.Marshal(console); marshalErr == nil {
		_ = os.WriteFile(filepath.Join(vmDir, "console.json"), data, 0o644)
	}
	a.emitLog("linux-vm", "Started Linux VM "+name)
	a.afterLinuxVMChange()
	return nil
}
