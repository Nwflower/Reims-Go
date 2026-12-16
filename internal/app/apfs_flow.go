package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// EFISystemPartitionGUID is the partition type GUID of a UEFI System Partition.
const EFISystemPartitionGUID = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"

// partitionDeviceRe matches a block device path under /dev, preventing argument
// injection into the shell commands below.
var partitionDeviceRe = regexp.MustCompile(`^/dev/[A-Za-z0-9_-]+$`)

// ApfsPartition is one mountable or bootable physical partition.
type ApfsPartition struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Size          string `json:"size"`
	FSType        string `json:"fstype"`
	Label         string `json:"label"`
	Mountpoint    string `json:"mountpoint"`
	Model         string `json:"model"`
	IsAPFS        bool   `json:"is_apfs"`
	IsEFI         bool   `json:"is_efi"`
	MountedByGUI  bool   `json:"mounted_by_gui"`
	HasOpenCore   bool   `json:"has_opencore"`
}

// ApfsBootResult reports what a boot-from-APFS attempt did.
type ApfsBootResult struct {
	OK         bool   `json:"ok"`
	Message    string `json:"message"`
	Partition  string `json:"partition"`
	LogFile    string `json:"log,omitempty"`
	PIDFile    string `json:"pidfile,omitempty"`
	PID        int    `json:"pid,omitempty"`
}

// ApfsMountResult reports a mount/unmount outcome.
type ApfsMountResult struct {
	OK          bool   `json:"ok"`
	Message     string `json:"message"`
	Mountpoint  string `json:"mountpoint"`
	Partition   string `json:"partition"`
}

func apfsMountRoot() string {
	return filepath.Join(os.Getenv("HOME"), "mnt", "partitions")
}

func apfsRun(cmd []string, timeout time.Duration) (int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			return 124, string(out)
		}
		return 1, string(out)
	}
	return 0, string(out)
}

func apfsKernelSupports(fs string) bool {
	data, err := os.ReadFile("/proc/filesystems")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[len(fields)-1] == fs {
			return true
		}
	}
	return false
}

func apfsCanReadDevice(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 1)
	_, err = f.Read(buf)
	return err == nil
}

func apfsCanWriteDevice(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 1)
	_, err = f.Read(buf)
	return err == nil
}

func apfsCurrentUser() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u := os.Getenv("LOGNAME"); u != "" {
		return u
	}
	return fmt.Sprintf("%d", os.Getuid())
}

func apfsMountPointFor(partPath string) string {
	name := strings.TrimPrefix(partPath, "/dev/")
	if name == "" {
		name = "partition"
	}
	return filepath.Join(apfsMountRoot(), name)
}

func apfsIsMounted(mountPoint string) bool {
	code, _ := apfsRun([]string{"mountpoint", "-q", mountPoint}, 5*time.Second)
	return code == 0
}

// ListApfsPartitions enumerates physical partitions and EFI system partitions.
func (a *App) ListApfsPartitions() []ApfsPartition {
	code, out := apfsRun([]string{"lsblk", "-J", "-o",
		"NAME,SIZE,FSTYPE,LABEL,MOUNTPOINT,TYPE,MODEL,PARTTYPE"}, 30*time.Second)
	if code != 0 {
		return nil
	}
	var data struct {
		BlockDevices []map[string]any `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return nil
	}

	var parts []ApfsPartition
	root := apfsMountRoot()

	var walk func(devs []map[string]any)
	walk = func(devs []map[string]any) {
		for _, dev := range devs {
			typ, _ := dev["type"].(string)
			name, _ := dev["name"].(string)
			isPart := typ == "part"
			isDisk := typ == "disk" && name != ""
			if !isPart && !isDisk {
				walk(toStringSlice(dev["children"]))
				continue
			}
			fstype := strings.ToLower(strOf(dev["fstype"]))
			parttype := strings.ToLower(strOf(dev["parttype"]))
			mount := strOf(dev["mountpoint"])
			p := ApfsPartition{
				Name:        name,
				Path:        "/dev/" + name,
				Size:        strOf(dev["size"]),
				FSType:      strOf(dev["fstype"]),
				Label:       strOf(dev["label"]),
				Mountpoint:  mount,
				Model:       strings.TrimSpace(strOf(dev["model"])),
				IsAPFS:      fstype == "apfs",
				IsEFI:       fstype == "vfat" || fstype == "fat" || fstype == "fat32" ||
					parttype == EFISystemPartitionGUID || mount == "/boot/efi",
			}
			if strings.Contains(mount, root) {
				p.MountedByGUI = true
			}
			if p.IsEFI && mount != "" {
				ocDir := filepath.Join(mount, "EFI", "OC")
				if _, err := os.Stat(filepath.Join(ocDir, "config.plist")); err == nil {
					p.HasOpenCore = true
				}
			}
			parts = append(parts, p)
			walk(toStringSlice(dev["children"]))
		}
	}
	walk(data.BlockDevices)
	return parts
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func toStringSlice(v any) []map[string]any {
	if raw, ok := v.([]any); ok {
		out := make([]map[string]any, 0, len(raw))
		for _, item := range raw {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// MountApfsPartition mounts a partition read-only under the GUI's mount root.
func (a *App) MountApfsPartition(partPath, fstype string) (ApfsMountResult, error) {
	if !partitionDeviceRe.MatchString(partPath) {
		return ApfsMountResult{}, fmt.Errorf("设备路径不合法: %s", partPath)
	}
	mountPoint := apfsMountPointFor(partPath)
	if err := os.MkdirAll(mountPoint, 0o755); err != nil {
		return ApfsMountResult{}, fmt.Errorf("无法创建挂载点: %s", err)
	}
	if apfsIsMounted(mountPoint) {
		return ApfsMountResult{OK: true, Message: "已挂载", Mountpoint: mountPoint, Partition: partPath}, nil
	}

	fstype = strings.ToLower(strings.TrimSpace(fstype))
	if fstype == "apfs" {
		if !apfsKernelSupports("apfs") {
			// Try to load the DKMS-built apfs module once; it is user-installed.
			code, _ := apfsRun([]string{"pkexec", "modprobe", "apfs"}, 60*time.Second)
			if code != 0 || !apfsKernelSupports("apfs") {
				return ApfsMountResult{}, fmt.Errorf("当前内核未加载 apfs 模块，无法只读挂载实体 APFS 分区")
			}
		}
		code, _ := apfsRun([]string{"mount", mountPoint}, 60*time.Second)
		if code == 0 && apfsIsMounted(mountPoint) {
			return ApfsMountResult{OK: true, Message: "APFS 数据卷已只读挂载（fstab，无需密码）",
				Mountpoint: mountPoint, Partition: partPath}, nil
		}
		if !apfsCanReadDevice(partPath) {
			user := apfsCurrentUser()
			code, out := apfsRun([]string{"pkexec", "setfacl", "-m", "u:" + user + ":r", partPath}, 120*time.Second)
			if code != 0 {
				return ApfsMountResult{}, fmt.Errorf("授权读取 %s 失败: %s", partPath, strings.TrimSpace(out))
			}
			if !apfsCanReadDevice(partPath) {
				return ApfsMountResult{}, fmt.Errorf("已授权但仍无法读取 %s", partPath)
			}
		}
		code, out := apfsRun([]string{"pkexec", "mount", "-t", "apfs", "-o", "ro,vol=0", partPath, mountPoint}, 90*time.Second)
		if code == 0 && apfsIsMounted(mountPoint) {
			return ApfsMountResult{OK: true, Message: "APFS 数据卷已只读挂载（内核模块）",
				Mountpoint: mountPoint, Partition: partPath}, nil
		}
		return ApfsMountResult{}, fmt.Errorf("APFS 挂载失败: %s", strings.TrimSpace(out))
	}

	code, out := apfsRun([]string{"udisksctl", "mount", "-b", partPath, "--options", "ro"}, 90*time.Second)
	if code != 0 {
		code, out = apfsRun([]string{"pkexec", "mount", "-o", "ro", partPath, mountPoint}, 90*time.Second)
		if code != 0 {
			return ApfsMountResult{}, fmt.Errorf("挂载失败: %s", strings.TrimSpace(out))
		}
	}
	return ApfsMountResult{OK: true, Message: "已只读挂载", Mountpoint: mountPoint, Partition: partPath}, nil
}

// UnmountApfsPartition unmounts a previously mounted partition.
func (a *App) UnmountApfsPartition(partPath string) (ApfsMountResult, error) {
	if !partitionDeviceRe.MatchString(partPath) {
		return ApfsMountResult{}, fmt.Errorf("设备路径不合法")
	}
	mountPoint := apfsMountPointFor(partPath)

	if _, statErr := os.Stat(mountPoint); statErr == nil {
		apfsRun([]string{"fusermount3", "-u", mountPoint}, 20*time.Second)
		if !apfsIsMounted(mountPoint) {
			return ApfsMountResult{OK: true, Message: "已卸载", Mountpoint: mountPoint, Partition: partPath}, nil
		}
	}

	code, _ := apfsRun([]string{"umount", mountPoint}, 30*time.Second)
	if code == 0 && !apfsIsMounted(mountPoint) {
		return ApfsMountResult{OK: true, Message: "已卸载", Mountpoint: mountPoint, Partition: partPath}, nil
	}

	code, _ = apfsRun([]string{"udisksctl", "unmount", "-b", partPath}, 60*time.Second)
	if code == 0 {
		return ApfsMountResult{OK: true, Message: "已卸载", Mountpoint: mountPoint, Partition: partPath}, nil
	}
	code, out := apfsRun([]string{"pkexec", "umount", mountPoint}, 60*time.Second)
	if code != 0 {
		return ApfsMountResult{}, fmt.Errorf("卸载失败: %s", strings.TrimSpace(out))
	}
	return ApfsMountResult{OK: true, Message: "已卸载", Mountpoint: mountPoint, Partition: partPath}, nil
}

// OpenApfsPartitionFolder opens the mount point in the file manager.
func (a *App) OpenApfsPartitionFolder(partPath string) error {
	if !partitionDeviceRe.MatchString(partPath) {
		return fmt.Errorf("设备路径不合法")
	}
	mountPoint := apfsMountPointFor(partPath)
	target := mountPoint
	if !apfsIsMounted(mountPoint) {
		code, out := apfsRun([]string{"findmnt", "-n", "-o", "TARGET", "-S", partPath}, 10*time.Second)
		if code == 0 && strings.TrimSpace(out) != "" {
			target = strings.TrimSpace(strings.Split(out, "\n")[0])
		}
	}
	if _, err := os.Stat(target); err != nil {
		return fmt.Errorf("挂载点不存在: %s", target)
	}
	cmd := exec.Command("xdg-open", target)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开失败: %s", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// ApfsRuntimePaths resolves the QEMU, ROM and a VM directory with OpenCore resources.
func (a *App) apfsRuntimePaths() (qemuPath, qemuImgPath, romPath, vmDir string, ok bool) {
	dataDir := a.apfsDataDir()
	candidates := []string{
		filepath.Join(dataDir, "qemu", "current", "bin"),
		"/opt/reims-vgpu/qemu/current/bin",
		filepath.Join(os.Getenv("HOME"), ".local", "share", "reims-ctl", "qemu", "current", "bin"),
	}
	for _, base := range candidates {
		p := filepath.Join(base, "qemu-system-x86_64")
		if _, err := os.Stat(p); err == nil {
			qemuPath = p
			qemuImgPath = filepath.Join(base, "qemu-img")
			break
		}
	}
	if qemuPath == "" {
		return
	}

	romBases := []string{
		filepath.Join(dataDir, "prebuilt"),
		"/opt/reims-vgpu/share/prebuilt",
	}
	for _, base := range romBases {
		if entries, err := os.ReadDir(base); err == nil {
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "ReimsGraphics-") && strings.HasSuffix(e.Name(), ".rom") {
					romPath = filepath.Join(base, e.Name())
					break
				}
			}
		}
		if romPath != "" {
			break
		}
	}
	if romPath == "" {
		return
	}

	vmsBase := filepath.Join(dataDir, "vms")
	if entries, err := os.ReadDir(vmsBase); err == nil {
		for _, e := range entries {
			vm := filepath.Join(vmsBase, e.Name())
			need := []string{"opencore.qcow2", "OVMF_CODE.fd", "OVMF_VARS.fd"}
			all := true
			for _, n := range need {
				if _, err := os.Stat(filepath.Join(vm, n)); err != nil {
					all = false
					break
				}
			}
			if all {
				vmDir = vm
				ok = true
				return
			}
		}
	}
	return
}

func (a *App) apfsDataDir() string {
	a.mu.Lock()
	cfgCopy := *a.cfg
	a.mu.Unlock()
	if env := os.Getenv("XDG_DATA_HOME"); env != "" && filepath.IsAbs(env) {
		return filepath.Join(env, "reims-ctl")
	}
	if cfgCopy.XDGDataDir() != "" {
		return filepath.Join(cfgCopy.XDGDataDir(), "reims-ctl")
	}
	return filepath.Join(os.Getenv("HOME"), ".local", "share", "reims-ctl")
}

func apfsPartitionInHostUse(partPath string) string {
	for _, target := range []string{"/", "/boot", "/boot/efi", "/home"} {
		code, out := apfsRun([]string{"findmnt", "-n", "-o", "SOURCE", target}, 10*time.Second)
		if code == 0 && strings.Contains(out, partPath) {
			return target
		}
	}
	return ""
}

func apfsCopyIfChanged(src, dst string) error {
	si, err := os.Stat(src)
	if err != nil {
		return err
	}
	if di, statErr := os.Stat(dst); statErr == nil && di.Size() == si.Size() && !di.ModTime().Before(si.ModTime()) {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// apfsHostOCDir finds an OpenCore installation on the host EFI partition.
// The physical macOS already boots through it, so its config is the right one
// for a physical APFS boot.
func apfsHostOCDir() string {
	candidates := []string{
		"/boot/efi/EFI/OC",
		"/boot/EFI/OC",
	}
	for _, dir := range candidates {
		if _, err := os.Stat(filepath.Join(dir, "config.plist")); err == nil {
			return dir
		}
	}
	return ""
}

// apfsBuilderPath prefers the builder shipped next to the binary, then the
// shared runtime location.
func (a *App) apfsBuilderPath() string {
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "build-apfs-opencore.sh")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p := filepath.Join(a.apfsShareDir(), "build-apfs-opencore.sh")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// ensureApfsOpenCore rebuilds vmDir/opencore-apfs.qcow2 from the host OC when
// its config has changed. The build needs root for losetup/mount, so it runs
// through pkexec once.
func (a *App) ensureApfsOpenCore(vmDir, qemuImgPath string) (string, error) {
	ocDir := apfsHostOCDir()
	if ocDir == "" {
		return "", fmt.Errorf("在 /boot/efi/EFI/OC 找不到 OpenCore")
	}
	out := filepath.Join(vmDir, "opencore-apfs.qcow2")
	marker := filepath.Join(vmDir, "opencore-apfs.source")
	info, statErr := os.Stat(filepath.Join(ocDir, "config.plist"))
	if statErr != nil {
		return "", statErr
	}
	want := fmt.Sprintf("ocbuild=6|%s|%d|%d", ocDir, info.ModTime().Unix(), info.Size())
	if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) == want {
		if _, err := os.Stat(out); err == nil {
			return out, nil
		}
	}
	builder := a.apfsBuilderPath()
	if builder == "" {
		return "", fmt.Errorf("找不到 build-apfs-opencore.sh")
	}
	code, buildOut := apfsRun([]string{"pkexec", builder, vmDir, ocDir, apfsCurrentUser(), qemuImgPath}, 10*time.Minute)
	if code != 0 {
		return "", fmt.Errorf("从 %s 生成 APFS OpenCore 失败: %s", ocDir, apfsTailString(buildOut, 300))
	}
	if _, err := os.Stat(out); err != nil {
		return "", fmt.Errorf("APFS OpenCore 镜像未生成")
	}
	_ = os.WriteFile(marker, []byte(want), 0o644)
	return out, nil
}

// BootApfsPartition launches QEMU against a physical APFS partition.
//
// This is a destructive-ish operation: the VM opens the APFS container for
// read-write, so any open state on the host (the GUI's read-only mount) must be
// released first. The caller must not run the physical macOS while booting it.
func (a *App) BootApfsPartition(partPath, efiPath string, attachEFI bool) (ApfsBootResult, error) {
	if !partitionDeviceRe.MatchString(partPath) {
		return ApfsBootResult{}, fmt.Errorf("设备路径不合法: %s", partPath)
	}

	code, out := apfsRun([]string{"lsblk", "-n", "-o", "FSTYPE", partPath}, 10*time.Second)
	if code != 0 || strings.TrimSpace(out) != "apfs" {
		return ApfsBootResult{}, fmt.Errorf("选定的分区不是 APFS，不能启动 macOS")
	}
	if used := apfsPartitionInHostUse(partPath); used != "" {
		return ApfsBootResult{}, fmt.Errorf("该分区承载 host 的 %s，不能直通", used)
	}

	qemuPath, qemuImgPath, romPath, vmDir, ok := a.apfsRuntimePaths()
	if !ok {
		return ApfsBootResult{}, fmt.Errorf("找不到含 OpenCore/OVMF 的 macOS VM 或定制版 QEMU")
	}

	// An EFI partition is no longer needed: the APFS OpenCore is rebuilt from
	// the host's own OpenCore installation, which already boots this macOS.
	_ = efiPath

	// Unmount the GUI's read-only mount to avoid host/VM contention on the container.
	name := strings.TrimPrefix(partPath, "/dev/")
	for _, mp := range []string{
		filepath.Join(apfsMountRoot(), name),
		filepath.Join(apfsMountRoot(), name+"-system"),
	} {
		if apfsIsMounted(mp) {
			code, out := apfsRun([]string{"umount", mp}, 30*time.Second)
			if code != 0 {
				return ApfsBootResult{}, fmt.Errorf("无法卸载 %s，请先关闭占用该目录的程序: %s", mp, strings.TrimSpace(out))
			}
		}
	}

	fmntCode, fmntOut := apfsRun([]string{"findmnt", "-n", "-o", "TARGET", "-S", partPath}, 10*time.Second)
	root := apfsMountRoot()
	external := false
	for _, line := range strings.Split(fmntOut, "\n") {
		_ = fmntCode
		line = strings.TrimSpace(line)
		if line != "" && !strings.Contains(line, root) {
			external = true
			break
		}
	}
	if external {
		return ApfsBootResult{}, fmt.Errorf("分区仍被挂载，请先卸载")
	}

	if !apfsCanWriteDevice(partPath) {
		user := apfsCurrentUser()
		code, out := apfsRun([]string{"pkexec", "setfacl", "-m", "u:" + user + ":rw", partPath}, 120*time.Second)
		if code != 0 {
			return ApfsBootResult{}, fmt.Errorf("授权读写 %s 失败: %s", partPath, strings.TrimSpace(out))
		}
		if !apfsCanWriteDevice(partPath) {
			return ApfsBootResult{}, fmt.Errorf("已授权但仍无法读写 %s", partPath)
		}
	}

	pidFile := filepath.Join(vmDir, "apfs-boot.pid")
	if data, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, convErr := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); convErr == nil && pid > 0 {
			if err := a.checkProcess(pid); err == nil {
				return ApfsBootResult{}, fmt.Errorf("APFS 系统似乎已在运行（pid %d），请先停止", pid)
			}
		}
		_ = os.Remove(pidFile)
	}

	logDir := filepath.Join(vmDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return ApfsBootResult{}, fmt.Errorf("无法创建日志目录: %s", err)
	}
	logFile := filepath.Join(logDir, "apfs-boot.log")

	opencoreImage := ""
	if opencoreImage == "" {
		// Build the APFS OpenCore from the host's own OC installation: it is
		// the one that already boots this physical macOS, and the builder
		// enables ScanPolicy=0 / ShowPicker / APFS jumpstart for it.
		if built, err := a.ensureApfsOpenCore(vmDir, qemuImgPath); err == nil {
			opencoreImage = built
		} else {
			// Fall back to the VM's own image on a private copy so a running
			// VM's write lock does not make QEMU exit.
			src := filepath.Join(vmDir, "opencore.qcow2")
			dst := filepath.Join(vmDir, "opencore-apfs-boot.qcow2")
			if _, statErr := os.Stat(src); statErr != nil {
				return ApfsBootResult{}, fmt.Errorf("找不到可用的 OpenCore：%v", err)
			}
			if copyErr := apfsCopyIfChanged(src, dst); copyErr != nil {
				return ApfsBootResult{}, fmt.Errorf("复制虚拟机 OpenCore 镜像失败: %s", copyErr)
			}
			opencoreImage = dst
		}
	}

	// OVMF_VARS is also write-locked by a running VM, so boot from a private copy.
	apfsVars := filepath.Join(vmDir, "OVMF_VARS-apfs.fd")
	if err := apfsCopyIfChanged(filepath.Join(vmDir, "OVMF_VARS.fd"), apfsVars); err != nil {
		return ApfsBootResult{}, fmt.Errorf("准备 APFS 启动的 OVMF 变量失败: %s", err)
	}

	cmd := a.apfsQemuCommand(qemuPath, vmDir, romPath, partPath, efiPath, attachEFI, opencoreImage, pidFile, apfsVars)

	logFd, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return ApfsBootResult{}, fmt.Errorf("无法打开日志文件: %s", err)
	}
	defer logFd.Close()
	fmt.Fprintf(logFd, "\n---- reims-vgpu APFS boot %s ----\n", partPath)

	cmd.Stdout = logFd
	cmd.Stderr = logFd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return ApfsBootResult{}, fmt.Errorf("无法启动 QEMU: %s", err)
	}

	// QEMU exits immediately if a flag is unsupported; do not report success then.
	time.Sleep(time.Second)
	if cmd.ProcessState != nil {
		tail := apfsTailFile(logFile, 600)
		return ApfsBootResult{}, fmt.Errorf("QEMU 启动后立即退出（码 %d）：%s", cmd.ProcessState.ExitCode(), tail)
	}

	return ApfsBootResult{
		OK:        true,
		Message:   fmt.Sprintf("正在从 %s 启动 macOS（OpenCore + reims-vgpu）", partPath),
		Partition: partPath,
		LogFile:   logFile,
		PIDFile:   pidFile,
		PID:       cmd.Process.Pid,
	}, nil
}

func (a *App) apfsShareDir() string {
	if exe, err := os.Executable(); err == nil {
		candidates := []string{
			filepath.Join(filepath.Dir(exe), "..", "share"),
			filepath.Join(filepath.Dir(exe), "share"),
			"/opt/reims-vgpu/share",
		}
		for _, c := range candidates {
			if _, err := os.Stat(filepath.Join(c, "build-apfs-opencore.sh")); err == nil {
				return c
			}
		}
	}
	return "/opt/reims-vgpu/share"
}

func apfsTailFile(path string, n int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := string(data)
	if len(text) > n {
		text = text[len(text)-n:]
	}
	return strings.TrimSpace(text)
}

func (a *App) checkProcess(pid int) error {
	return syscall.Kill(pid, 0)
}

// apfsQemuCommand builds the QEMU invocation for a physical APFS boot.
func (a *App) apfsQemuCommand(qemuPath, vmDir, romPath, partPath, efiPath string, attachEFI bool,
	opencoreImage, pidFile, ovmfVars string) *exec.Cmd {

	cpus := 4
	memoryMIB := 8192
	mac := "52:54:00:76:ec:9c"

	if cfgData, err := os.ReadFile(filepath.Join(vmDir, "vm.toml")); err == nil {
		var vmc struct {
			CPUs       int    `toml:"cpus"`
			MemoryMIB  int    `toml:"memory_mib"`
			MAC        string `toml:"mac"`
		}
		if tomlErr := toml.Unmarshal(cfgData, &vmc); tomlErr == nil {
			if vmc.CPUs > 0 {
				cpus = vmc.CPUs
			}
			if vmc.MemoryMIB > 0 {
				memoryMIB = vmc.MemoryMIB
			}
			if vmc.MAC != "" {
				mac = vmc.MAC
			}
		}
	}

	args := []string{
		"-name", "apfs-boot",
		"-machine", "q35,sata=off,memory-backend=ram,dump-guest-core=off,max-ram-below-4g=1G",
		"-object", fmt.Sprintf("memory-backend-memfd,id=ram,size=%dM,share=on,prealloc=on,prealloc-threads=%d",
			memoryMIB, min(cpus, 8)),
		"-accel", "kvm",
		"-m", fmt.Sprintf("%dM", memoryMIB),
		"-cpu", "Skylake-Client-noTSX-IBRS,kvm=on,vendor=GenuineIntel,+invtsc,+ssse3,+sse4.2,+popcnt,+avx,+aes,+xsave,+xsaveopt,check",
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", cpus, cpus),
		"-global", "ICH9-LPC.acpi-pci-hotplug-with-bridge-support=off",
		"-global", "ICH9-LPC.disable_s3=1",
		"-device", "pcie-root-port,bus=pcie.0,addr=0x1,slot=1,speed=16,width=32",
		"-device", "isa-applesmc,osk=ourhardworkbythesewordsguardedpleasedontsteal(c)AppleComputerInc",
		"-drive", "if=pflash,format=raw,readonly=on,file=" + filepath.Join(vmDir, "OVMF_CODE.fd"),
		"-drive", "if=pflash,format=raw,file=" + ovmfVars,
		"-smbios", "type=2",
		"-smbios", "type=16,error_correction=3",
		"-smbios", "type=17,speed=2666,memory_type=26,slots=4,form_factor=13",
		"-device", "ich9-ahci,id=sata,addr=0x2",
		"-drive", "id=opencore,if=none,format=qcow2,file=" + opencoreImage + ",snapshot=on",
		"-device", "ide-hd,bus=sata.2,drive=opencore,bootindex=1",
	}

	if attachEFI && efiPath != "" {
		args = append(args,
			"-drive", "id=realfi,if=none,format=raw,file="+efiPath+",readonly=on",
			"-device", "nvme,drive=realfi,serial=reims-realfi,addr=0xb",
		)
	}

	args = append(args,
		"-drive", "id=apfs,if=none,format=raw,file="+partPath+",cache=none",
		// NVMe with NvmExpressDxe enabled in config; this is the layout the
		// original Physical-APFS boot used.
		"-device", "nvme,drive=apfs,serial=reims-apfs,addr=0xa",
		"-netdev", "user,id=net0,ipv6=off",
		"-device", fmt.Sprintf("virtio-net-pci,netdev=net0,id=net0,mac=%s,addr=0x3", mac),
		"-vga", "none",
		"-device", fmt.Sprintf("reims-graphics-pci,id=gfx,bus=pcie.0,addr=0x4,romfile=%s,displays=4,connected=1", romPath),
		"-device", "qemu-xhci,id=xhci,addr=0x5,conditional-intr-mapping=on,p2=7,p3=7",
		"-device", "usb-kbd,id=kbd,bus=xhci.0",
		"-device", "usb-tablet,id=tablet,bus=xhci.0",
		"-audiodev", "pipewire,id=snd0",
		"-device", "virtio-sound-pci,id=audio,audiodev=snd0,addr=0x7,streams=1",
		"-device", "virtio-sound-pci,id=audioin,audiodev=snd0,addr=0x8,streams=1,input-streams=1",
		"-device", "ich9-intel-hda,id=hda,addr=0x1b",
		"-device", "hda-output,bus=hda.0,audiodev=snd0",
		"-display", "none",
		"-serial", "none",
		"-monitor", "none",
		"-pidfile", pidFile,
	)

	cmd := exec.Command(qemuPath, args...)
	env := os.Environ()
	env = removeEnv(env, "REIMS_VGPU_WINDOW")
	env = setEnv(env, "REIMS_VGPU_LOG", "warn")
	cmd.Env = env
	return cmd
}

func removeEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func setEnv(env []string, key, value string) []string {
	out := removeEnv(env, key)
	return append(out, key+"="+value)
}

func apfsTailString(s string, n int) string {
	s = strings.TrimSpace(s)
	if n > 0 && len(s) > n {
		s = s[len(s)-n:]
	}
	return s
}
