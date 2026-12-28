package app

// Windows VMs created from a built-in official ISO catalog. The physical NTFS
// boot flow in windows_flow.go is intentionally left intact.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// WindowsImage is one entry in the built-in image catalog. URLs point at
// Microsoft's own static download host; no image is redistributed by this app.
type WindowsImage struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Arch     string `json:"arch"`
	Language string `json:"language"`
	Filename string `json:"filename"`
	Size     string `json:"size"`
	URL      string `json:"url,omitempty"`
	Cached   bool   `json:"cached"`
	Path     string `json:"path,omitempty"`
}

type WindowsVMInfo struct {
	Name      string `json:"name"`
	Image     string `json:"image"`
	Installed bool   `json:"installed"`
	CPUs      int    `json:"cpus"`
	MemoryMiB int    `json:"memory_mib"`
	DiskGB    int    `json:"disk_gib"`
}

type windowsVMConfig struct {
	Image     string `json:"image"`
	Installed bool   `json:"installed"`
	CPUs      int    `json:"cpus"`
	MemoryMiB int    `json:"memory_mib"`
	DiskGB    int    `json:"disk_gib"`
	CreatedAt string `json:"created_at"`
}

var builtinWindowsImages = []WindowsImage{
	{
		ID:       "win11-25h2-zh-cn-x64",
		Name:     "Windows 11 25H2 简体中文 x64（多版本）",
		Version:  "25H2",
		Arch:     "x64",
		Language: "zh-CN",
		Filename: "Win11_25H2_Chinese_Simplified_x64.iso",
		Size:     "7.2 GiB",
		URL:      "https://software-static.download.prss.microsoft.com/dbazure/888969d5-f34g-4e03-ac9d-1f9786c66749/26200.6584.250915-1905.25h2_ge_release_svc_refresh_CLIENT_CONSUMER_x64FRE_zh-cn.iso",
	},
}

var (
	windowsDownloadMu sync.Mutex
	windowsDownloads  = map[string]string{}
)

func windowsISOPath(cfg config.Config, image WindowsImage) string {
	return filepath.Join(cfg.DataRoot, "downloads", "windows", image.Filename)
}

// windowsPEISOPath points at the bundled FirPE rescue/install environment ISO.
// It is a standard UEFI-bootable WinPE image: booting it drops straight into a
// PE desktop (no "Press any key"), where the user can run Windows Installer.
// This replaces the old efisys_noprompt NVMe trick, whose cdboot_noprompt.efi
// crashed with a page fault when detached from its El Torito CD context.
func windowsPEISOPath(cfg config.Config) string {
	return filepath.Join(cfg.DataRoot, "downloads", "windows", "FirPE-V1.9.2.iso")
}

// windowsInstallFirmware prepares a stock (distro-provided) OVMF pair for the
// installation phase. The custom reims-vgpu firmware cannot boot FirPE: that
// ISO's El Torito table only carries a legacy BIOS (platform 0x00) entry with
// no UEFI (0xEF) entry, and the custom firmware's fallback from "starting
// Boot0002 DVD-ROM" to \EFI\BOOT\BOOTX64.EFI stalls forever at the TianoCore
// splash. Stock OVMF handles that fallback and drops into the PE desktop.
//
// Files are copied once into the VM directory so a running VM never writes the
// shared system templates, and so a rebuilt deb does not depend on the system
// ovmf package being present at boot time. Returns (codePath, varsPath, error).
func windowsInstallFirmware(vmDir string, installed bool) (string, string, error) {
	codeSrc := ""
	varsSrc := ""
	for _, p := range []string{
		"/usr/share/OVMF/OVMF_CODE_4M.fd",
		"/usr/share/edk2/ovmf/OVMF_CODE.fd",
		"/usr/share/ovmf/OVMF.fd",
	} {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			codeSrc = p
			break
		}
	}
	for _, p := range []string{
		"/usr/share/OVMF/OVMF_VARS_4M.fd",
		"/usr/share/edk2/ovmf/OVMF_VARS.fd",
		"/usr/share/ovmf/OVMF_VARS.fd",
	} {
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			varsSrc = p
			break
		}
	}
	if codeSrc == "" || varsSrc == "" {
		return "", "", fmt.Errorf("找不到系统标准 OVMF（需要 /usr/share/OVMF/OVMF_CODE_4M.fd 与 OVMF_VARS_4M.fd）")
	}
	codeDst := filepath.Join(vmDir, "OVMF_CODE-std.fd")
	varsDst := filepath.Join(vmDir, "OVMF_VARS-std.fd")
	if err := copyFileIfChanged(codeSrc, codeDst); err != nil {
		return "", "", err
	}
	// During installation, always seed VARS from a clean template so boot
	// options are regenerated from bootindex each launch (FirPE must win).
	// Once Windows is installed, keep the existing VARS untouched: the guest
	// wrote its "Windows Boot Manager" option into it, and resetting it would
	// lose the only boot option that can start Windows.
	if !installed {
		if err := copyFileForce(varsSrc, varsDst); err != nil {
			return "", "", err
		}
	} else if _, err := os.Stat(varsDst); os.IsNotExist(err) {
		if err := copyFileForce(varsSrc, varsDst); err != nil {
			return "", "", err
		}
	}
	return codeDst, varsDst, nil
}

func copyFileIfChanged(src, dst string) error {
	if s, err := os.Stat(dst); err == nil && s.Size() > 0 {
		if a, e1 := os.ReadFile(src); e1 == nil {
			if b, e2 := os.ReadFile(dst); e2 == nil && string(a) == string(b) {
				return nil
			}
		}
	}
	return copyFileForce(src, dst)
}

func copyFileForce(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func windowsImageByID(id string) (WindowsImage, bool) {
	for _, image := range builtinWindowsImages {
		if image.ID == id {
			return image, true
		}
	}
	return WindowsImage{}, false
}

// ListWindowsImages returns the built-in catalog, marking which ISOs are cached.
func (a *App) ListWindowsImages() []WindowsImage {
	cfg := a.runtimeConfig()
	out := make([]WindowsImage, 0, len(builtinWindowsImages))
	for _, image := range builtinWindowsImages {
		path := filepath.Join(cfg.DataRoot, "downloads", "windows", image.Filename)
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			image.Cached = true
			image.Path = path
			image.Size = fmt.Sprintf("%.1f GiB", float64(info.Size())/(1024*1024*1024))
		}
		out = append(out, image)
	}
	return out
}

// DownloadWindowsImage downloads a built-in Windows ISO in the background.
// A partial file is resumed with HTTP Range, so a cancelled download does not
// start over.
func (a *App) DownloadWindowsImage(id string) (string, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	image, ok := windowsImageByID(strings.TrimSpace(id))
	if !ok {
		return "", fmt.Errorf("未知的 Windows 镜像: %s", id)
	}
	windowsDownloadMu.Lock()
	if taskID, busy := windowsDownloads[image.ID]; busy {
		windowsDownloadMu.Unlock()
		return taskID, nil
	}
	windowsDownloadMu.Unlock()

	cfg := a.runtimeConfig()
	dir := filepath.Join(cfg.DataRoot, "downloads", "windows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, image.Filename)
	if info, err := os.Stat(dest); err == nil && info.Size() > 0 {
		return "", nil
	}
	partial := dest + ".part"

	a.ensureTaskEmitter()
	// Detach from the Wails lifecycle context: a background ISO download must
	// survive UI navigation and only stop when the user cancels this task.
	ctx, cancel := context.WithCancel(context.Background())
	taskID := a.tasks.mgr.startWithInstaller("windows-image-download", image.Name, "", "windows-image", image.ID, "downloading", cancel)
	windowsDownloadMu.Lock()
	windowsDownloads[image.ID] = taskID
	windowsDownloadMu.Unlock()

	go func() {
		defer cancel()
		defer func() {
			windowsDownloadMu.Lock()
			delete(windowsDownloads, image.ID)
			windowsDownloadMu.Unlock()
		}()
		err := a.downloadWindowsISO(ctx, image, partial, dest, taskID)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				a.emitLog("windows-image", "Windows ISO download paused; click Download again to resume")
			} else {
				a.emitLog("windows-image", "Windows ISO download failed: "+err.Error())
			}
			a.tasks.mgr.finish(taskID, "", err)
			return
		}
		a.emitLog("windows-image", "Windows ISO ready: "+dest)
		a.tasks.mgr.finish(taskID, dest, nil)
	}()
	return taskID, nil
}

func (a *App) downloadWindowsISO(ctx context.Context, image WindowsImage, partial, dest, taskID string) error {
	const maxAttempts = 12
	client := &http.Client{Timeout: 0}
	buf := make([]byte, 1<<20)

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var done int64
		if info, err := os.Stat(partial); err == nil {
			done = info.Size()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, image.URL, nil)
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
			if attempt == maxAttempts {
				return err
			}
			time.Sleep(time.Duration(attempt) * time.Second)
			continue
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && done > 0 {
			_ = resp.Body.Close()
			_ = os.Remove(partial)
			a.tasks.mgr.update(taskID, host.Update{Kind: host.KindStep, Step: "restarting download", Done: 0, Total: 0, Percent: -1})
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			status := resp.Status
			_ = resp.Body.Close()
			return fmt.Errorf("下载失败: HTTP %s", status)
		}
		if resp != nil && resp.StatusCode == http.StatusOK && done > 0 {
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
		{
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
		}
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
			if attempt == maxAttempts {
				return readErr
			}
			a.tasks.mgr.update(taskID, host.Update{Kind: host.KindStep, Step: "retrying download", Done: done, Total: total, Percent: -1})
			time.Sleep(time.Duration(attempt) * time.Second)
			continue
		}
		if completed {
			return os.Rename(partial, dest)
		}
	}
	return fmt.Errorf("download did not complete")
}

// DeleteWindowsImage removes a cached Windows ISO.
func (a *App) DeleteWindowsImage(id string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	image, ok := windowsImageByID(strings.TrimSpace(id))
	if !ok {
		return fmt.Errorf("未知的 Windows 镜像: %s", id)
	}
	cfg := a.runtimeConfig()
	path := windowsISOPath(cfg, image)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(path + ".part")
	return nil
}

// ListWindowsVMs lists VMs created by this Windows flow.
func (a *App) ListWindowsVMs() []WindowsVMInfo {
	cfg := a.runtimeConfig()
	root := cfg.VMsRoot()
	vmDirs := make(map[string]string)
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && windowsVMNameRe.MatchString(entry.Name()) {
				vmDirs[entry.Name()] = filepath.Join(root, entry.Name())
			}
		}
	}
	// Include Windows VMs stored in a custom directory or migrated elsewhere.
	if registered, err := reims.ListRegisteredVMs(cfg.DataRoot); err == nil {
		for _, vm := range registered {
			if windowsVMNameRe.MatchString(vm.Name) && vm.Directory != "" {
				if _, ok := vmDirs[vm.Name]; !ok {
					vmDirs[vm.Name] = vm.Directory
				}
			}
		}
	}
	out := make([]WindowsVMInfo, 0, len(vmDirs))
	for name, dir := range vmDirs {
		data, err := os.ReadFile(filepath.Join(dir, "windows-vm.json"))
		if err != nil {
			continue
		}
		var conf windowsVMConfig
		if json.Unmarshal(data, &conf) != nil {
			continue
		}
		out = append(out, WindowsVMInfo{
			Name: name, Image: conf.Image, Installed: conf.Installed,
			CPUs: conf.CPUs, MemoryMiB: conf.MemoryMiB, DiskGB: conf.DiskGB,
		})
	}
	return out
}

var windowsVMNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// CreateWindowsVM creates a Windows VM directory, disk and OVMF files. The ISO
// stays in the shared download cache; the VM starts through the custom Windows
// launcher in StartVM.
func (a *App) CreateWindowsVM(name, imageID string, cpus, memoryMiB, diskGB int) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if !windowsVMNameRe.MatchString(name) {
		return fmt.Errorf("虚拟机名称不合法，只允许字母、数字、点、下划线和连字符")
	}
	image, ok := windowsImageByID(strings.TrimSpace(imageID))
	if !ok {
		return fmt.Errorf("未知的 Windows 镜像: %s", imageID)
	}
	cfg := a.runtimeConfig()
	iso := windowsISOPath(cfg, image)
	if info, err := os.Stat(iso); err != nil || info.Size() <= 0 {
		return fmt.Errorf("镜像尚未下载完成: %s", image.Name)
	}
	qemuPath, _, romPath, sourceVMDir, ok := a.apfsRuntimePaths()
	if !ok || romPath == "" || sourceVMDir == "" {
		return fmt.Errorf("找不到含 OVMF / reims-vgpu ROM 的运行时")
	}
	vmRoot := cfg.VMsRoot()
	vmDir := filepath.Join(vmRoot, name)
	if _, err := os.Stat(vmDir); err == nil {
		return fmt.Errorf("虚拟机已存在: %s", name)
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return err
	}
	cleanup := func() { _ = os.RemoveAll(vmDir) }
	fail := func(err error) error { cleanup(); return err }

	if cpus < 2 {
		cpus = 4
	}
	if memoryMiB < 2048 {
		memoryMiB = 4096
	}
	if diskGB < 40 {
		diskGB = 80
	}
	qemuImg := filepath.Join(filepath.Dir(qemuPath), "qemu-img")
	if _, err := os.Stat(qemuImg); err != nil {
		qemuImg = "qemu-img"
	}
	code, out := apfsRun([]string{qemuImg, "create", "-f", "qcow2", filepath.Join(vmDir, "disk.qcow2"), fmt.Sprintf("%dG", diskGB)}, 5*time.Minute)
	if code != 0 {
		return fail(fmt.Errorf("创建磁盘失败: %s", strings.TrimSpace(out)))
	}
	for _, pair := range [][2]string{{"OVMF_CODE.fd", "OVMF_CODE.fd"}, {"OVMF_VARS.fd", "OVMF_VARS.fd"}, {"opencore.qcow2", "opencore.qcow2"}} {
		data, err := os.ReadFile(filepath.Join(sourceVMDir, pair[0]))
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(filepath.Join(vmDir, pair[1]), data, 0o644); err != nil {
			return fail(err)
		}
	}

	conf := windowsVMConfig{Image: image.ID, CPUs: cpus, MemoryMiB: memoryMiB, DiskGB: diskGB, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	data, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(vmDir, "windows-vm.json"), data, 0o644); err != nil {
		return fail(err)
	}
	toml := fmt.Sprintf(`name = %q
profile = "q35-x86_64"
cpus = %d
memory_mib = %d
disk = "disk.qcow2"
disk_format = "qcow2"
stop_timeout_secs = 90
graphics = "reims-vgpu"

[display]
resolution = "1920x1080"
borderless = false

[gpu]

[audio]
enabled = true

[network]
enabled = true

[logs]
enabled = true
level = "info"

[q35]
opencore = "opencore.qcow2"
opencore_format = "qcow2"
firmware_code = "OVMF_CODE.fd"
firmware_vars = "OVMF_VARS.fd"
cpu_model = "Skylake-Client-noTSX-IBRS"
cpu_flags = "+ssse3,+sse4.2,+popcnt,+avx,+aes,+xsave,+xsaveopt,check"
disk_controller = "nvme"
disk_port = 3
`, name, cpus, memoryMiB)
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(toml), 0o644); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(filepath.Join(vmDir, "logs"), 0o755); err != nil {
		return fail(err)
	}
	registryPath := filepath.Join(cfg.XDGConfigDir(), "reims-ctl", "vms.toml")
	if err := os.MkdirAll(filepath.Dir(registryPath), 0o755); err != nil {
		return fail(err)
	}
	registry, _ := os.ReadFile(registryPath)
	if !strings.Contains(string(registry), fmt.Sprintf("name = %q", name)) {
		entry := fmt.Sprintf("\n[[vm]]\nname = %q\ndir = %q\n", name, vmDir)
		f, err := os.OpenFile(registryPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return fail(err)
		}
		if _, err := f.WriteString(entry); err != nil {
			_ = f.Close()
			return fail(err)
		}
		if err := f.Close(); err != nil {
			return fail(err)
		}
	}
	a.emitLog("windows-vm", "Created Windows VM "+name)
	return nil
}

// EjectWindowsImage marks the VM as installed so later boots do not attach the ISO.
func (a *App) EjectWindowsImage(name string) error {
	vmDir, conf, err := a.loadWindowsVM(name)
	if err != nil {
		return err
	}
	conf.Installed = true
	data, _ := json.MarshalIndent(conf, "", "  ")
	return os.WriteFile(filepath.Join(vmDir, "windows-vm.json"), data, 0o644)
}

func (a *App) loadWindowsVM(name string) (string, windowsVMConfig, error) {
	var conf windowsVMConfig
	if !windowsVMNameRe.MatchString(strings.TrimSpace(name)) {
		return "", conf, fmt.Errorf("虚拟机名称不合法: %s", name)
	}
	cfg := a.runtimeConfig()
	name = strings.TrimSpace(name)
	vmDir := filepath.Join(cfg.VMsRoot(), name)
	if _, err := os.Stat(filepath.Join(vmDir, "windows-vm.json")); err != nil {
		if registered, rerr := reims.ListRegisteredVMs(cfg.DataRoot); rerr == nil {
			for _, vm := range registered {
				if strings.EqualFold(vm.Name, name) && vm.Directory != "" {
					if _, serr := os.Stat(filepath.Join(vm.Directory, "windows-vm.json")); serr == nil {
						vmDir = vm.Directory
						break
					}
				}
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(vmDir, "windows-vm.json"))
	if err != nil {
		return "", conf, fmt.Errorf("不是 Windows 虚拟机: %s", name)
	}
	if err := json.Unmarshal(data, &conf); err != nil {
		return "", conf, err
	}
	return vmDir, conf, nil
}

func isWindowsVM(vmDir string) bool {
	_, err := os.Stat(filepath.Join(vmDir, "windows-vm.json"))
	return err == nil
}

// windowsEnsureEFIBoot extracts Microsoft's no-prompt EFI boot image from the
// ISO. Attaching it as a first boot disk avoids OVMF's CD "press any key"
// timeout while the ISO itself stays attached as the installer source.
func windowsEnsureEFIBoot(vmDir, iso string) (string, error) {
	path := filepath.Join(vmDir, "efi-boot.img")
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return path, nil
	}
	var buf bytes.Buffer
	cmd := exec.Command("7z", "e", "-so", iso, "efi/microsoft/boot/efisys_noprompt.bin")
	cmd.Stdout = &buf
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("提取无提示 EFI 启动镜像失败: %w", err)
	}
	if buf.Len() < 1024*1024 {
		return "", fmt.Errorf("无提示 EFI 启动镜像无效（%d 字节）", buf.Len())
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// startWindowsVM launches QEMU directly. It is called from StartVM after a
// driver resolve, so the regular VM list and UI continue to work.
func (a *App) startWindowsVM(vmDir string) error {
	confData, err := os.ReadFile(filepath.Join(vmDir, "windows-vm.json"))
	if err != nil {
		return err
	}
	var conf windowsVMConfig
	if err := json.Unmarshal(confData, &conf); err != nil {
		return err
	}
	cfg := a.runtimeConfig()
	qemuPath, _, romPath, _, ok := a.apfsRuntimePaths()
	if !ok || qemuPath == "" || romPath == "" {
		return fmt.Errorf("找不到定制版 QEMU 或 reims-vgpu ROM")
	}
	if conf.CPUs < 2 {
		conf.CPUs = 4
	}
	if conf.MemoryMiB < 2048 {
		conf.MemoryMiB = 4096
	}
	// Firmware: always use the stock OVMF pair for both install and installed
	// phases. FirPE only has a legacy-BIOS El Torito entry, which the custom
	// reims-vgpu firmware cannot fall back from to \EFI\BOOT\BOOTX64.EFI (it
	// stalls at TianoCore). More importantly, Windows is installed under stock
	// OVMF, which writes its "Windows Boot Manager" boot option into
	// OVMF_VARS-std.fd -- booting the installed VM with the custom firmware and
	// its OVMF_VARS.fd loses that option and loops at "Failed to boot".
	// The VARS file is only seeded from the clean template on first install;
	// afterwards it persists so the Windows boot option survives.
	firmwareCode, firmwareVars, err := windowsInstallFirmware(vmDir, conf.Installed)
	if err != nil {
		return err
	}
	name := filepath.Base(vmDir)
	pidFile := filepath.Join(vmDir, "qemu.pid")
	if data, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, convErr := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); convErr == nil && pid > 0 {
			if err := a.checkProcess(pid); err == nil {
				return fmt.Errorf("Windows 虚拟机 %s 已在运行（pid %d）", name, pid)
			}
		}
		_ = os.Remove(pidFile)
	}
	qmpSock := filepath.Join(vmDir, "qmp.sock")
	_ = os.Remove(qmpSock)

	// Installation uses stock OVMF to boot FirPE. That firmware + the FirPE
	// bootloader stalls at TianoCore with the custom Skylake CPU model
	// (specifically +invtsc/check) and the memfd memory backend, so use a plain
	// q35 machine and qemu64 CPU for installation. Once Windows is installed we
	// restore the tuned machine/CPU for the reims-vgpu accelerated desktop.
	machineArg := "q35,accel=kvm,vmport=off,dump-guest-core=off,memory-backend=ram,max-ram-below-4g=1G"
	cpuArg := "Skylake-Client-noTSX-IBRS,kvm=on,vendor=GenuineIntel,+invtsc,+ssse3,+sse4.2,+popcnt,+avx,+aes,+xsave,+xsaveopt,check"
	memObj := []string{
		"-object", fmt.Sprintf("memory-backend-memfd,id=ram,size=%dM,share=on,prealloc=on,prealloc-threads=%d", conf.MemoryMiB, min(conf.CPUs, 8)),
	}
	if !conf.Installed {
		machineArg = "q35,accel=kvm"
		cpuArg = "qemu64"
		memObj = nil
	}

	args := []string{
		"-name", name,
		// Windows keeps the ICH9 IDE bus enabled (unlike the macOS flow which
		// sets sata=off). The FirPE boot CD is attached to ide.0; disabling the
		// bus would make "Bus 'ide.0' not found" and leave a black screen.
		"-machine", machineArg,
	}
	args = append(args, memObj...)
	args = append(args,
		"-cpu", cpuArg,
		"-global", "ICH9-LPC.acpi-pci-hotplug-with-bridge-support=off",
		"-global", "ICH9-LPC.disable_s3=1",
		"-m", fmt.Sprintf("%dM", conf.MemoryMiB),
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", conf.CPUs, conf.CPUs),
		"-rtc", "base=localtime",
		// NOTE: pcie-root-port at addr=0x1/slot=1 is only added in the installed
		// branch below (with -vga none + reims-vgpu). During installation we use
		// -vga std, which occupies PCIe slot 1 itself; keeping the root port here
		// made QEMU abort with "slot 1 in use by VGA" and no VM window appeared.
		"-drive", "if=pflash,format=raw,readonly=on,file="+firmwareCode,
		"-drive", "if=pflash,format=raw,file="+firmwareVars,
		"-drive", "id=disk,if=none,format=qcow2,file="+filepath.Join(vmDir, "disk.qcow2"),
	)
	// The system disk uses the ICH9 IDE/SATA bus (ide.2) rather than NVMe:
	// FirPE does not enumerate an NVMe disk (it appeared as nothing in "This
	// PC"), so the installer had no target volume. On the same bus as the two
	// CD-ROMs (ide.0/ide.1) it shows up as a normal 99.9 GB drive. Both install
	// and installed phases use the same controller so switching phases after
	// installation never changes the boot device and triggers a BSOD.
	if conf.Installed {
		args = append(args, "-device", "ide-hd,bus=ide.2,drive=disk,bootindex=0")
	} else {
		args = append(args, "-device", "ide-hd,bus=ide.2,drive=disk,bootindex=2")
	}
	if !conf.Installed {
		image, ok := windowsImageByID(conf.Image)
		if !ok {
			return fmt.Errorf("Windows 镜像配置无效: %s", conf.Image)
		}
		iso := windowsISOPath(cfg, image)
		if _, err := os.Stat(iso); err != nil {
			return fmt.Errorf("找不到 Windows 安装镜像: %s", iso)
		}
		peISO := windowsPEISOPath(cfg)
		if _, err := os.Stat(peISO); err != nil {
			return fmt.Errorf("找不到 FirPE 引导镜像: %s", peISO)
		}
		// Boot from FirPE (a clean UEFI WinPE that drops into a desktop with no
		// "Press any key" prompt), and expose the Windows ISO as a second CD so
		// the installer can be launched from inside PE. Both CDs use the ICH9
		// IDE bus: the custom OVMF/vGPU build fails to boot El Torito images
		// from virtio-scsi, while ide-cd boots the PE desktop reliably.
		args = append(args,
			"-drive", "id=peiso,if=none,format=raw,readonly=on,media=cdrom,file="+peISO,
			"-device", "ide-cd,bus=ide.0,drive=peiso,bootindex=0",
			"-drive", "id=winiso,if=none,format=raw,readonly=on,media=cdrom,file="+iso,
			"-device", "ide-cd,bus=ide.1,drive=winiso,bootindex=1",
		)
	}
	args = append(args,
		"-netdev", "user,id=net0,ipv6=off",
		"-device", "virtio-net-pci,netdev=net0,id=net0,addr=0x3",
	)
	// During installation reims-vgpu stalls WinPE at the TianoCore splash
	// (its GOP ROM does not initialize under the PE boot path), so use a
	// standard VGA plus a native GTK window for a usable, reliable installer
	// desktop. Once Windows is installed, switch back to reims-vgpu for the
	// accelerated desktop (rendered by the app's own viewer).
	displayMode := "none"
	if conf.Installed {
		args = append(args,
			"-device", "pcie-root-port,bus=pcie.0,addr=0x1,slot=1,speed=16,width=32",
			"-vga", "none",
			"-device", fmt.Sprintf("reims-graphics-pci,id=gfx,bus=pcie.0,addr=0x4,romfile=%s,displays=4,connected=1", romPath),
		)
	} else {
		// Use an explicit VGA device with a capped 1280x720 framebuffer: plain
		// "-vga std" lets FirPE's bootloader pick 2048x2048, which overflows a
		// 1920x1080 desktop and makes the GTK window too large to use.
		args = append(args,
			"-device", "VGA,xres=1280,yres=720,xmax=1280,ymax=720",
			"-k", "en-us",
		)
		displayMode = "gtk,window-close=off"
	}
	args = append(args,
		"-device", "qemu-xhci,id=xhci,addr=0x5",
		"-device", "usb-kbd,id=kbd,bus=xhci.0",
		"-device", "usb-tablet,id=tablet,bus=xhci.0",
		"-audiodev", "pipewire,id=snd0",
		"-device", "ich9-intel-hda,id=hda,addr=0x1b",
		"-device", "hda-output,bus=hda.0,audiodev=snd0",
		"-display", displayMode,
		"-serial", "file:"+filepath.Join(vmDir, "logs", "serial.log"),
		"-msg", "timestamp=on",
		"-monitor", "none",
		"-qmp", "unix:"+qmpSock+",server=on,wait=off",
		"-pidfile", pidFile,
	)
	cmd := exec.Command(qemuPath, args...)
	env := removeEnv(os.Environ(), "REIMS_VGPU_WINDOW")
	env = setEnv(env, "REIMS_VGPU_LOG", "warn")
	// Installation uses -display gtk, which needs an X display. The app may be
	// launched from a Wayland session where DISPLAY is unset in its environment;
	// fall back to XWayland's :0 so the installer window can still be created.
	if os.Getenv("DISPLAY") == "" {
		env = setEnv(env, "DISPLAY", ":0")
	}
	// The installed desktop renders through reims-vgpu; open its window
	// through SDL's x11 driver so the app can embed it (internal/xembed).
	if conf.Installed && os.Getenv("SDL_VIDEO_DRIVER") == "" {
		env = setEnv(env, "SDL_VIDEO_DRIVER", "x11")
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
		return fmt.Errorf("Windows 虚拟机启动后立即退出: %v", err)
	case <-time.After(time.Second):
	}
	a.emitLog("windows-vm", "Started Windows VM "+name)
	return nil
}
