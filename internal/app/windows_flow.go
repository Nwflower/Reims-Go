package app

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// WindowsDisk describes one physical disk that contains a bootable Windows NTFS
// installation. Only the Windows system partition and its ESP are passed
// through; the ESP is wrapped in a small GPT image so UEFI can map its path.
var windowsBlockDeviceRe = regexp.MustCompile(`^/dev/[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)?$`)

type WindowsDisk struct {
	Name             string   `json:"name"`
	Path             string   `json:"path"`
	Size             string   `json:"size"`
	Model            string   `json:"model"`
	DiskUUID         string   `json:"disk_uuid,omitempty"`
	SystemPartition  string   `json:"system_partition"`
	SystemPartUUID   string   `json:"system_partuuid,omitempty"`
	SystemLabel      string   `json:"system_label"`
	SystemSize       string   `json:"system_size"`
	SystemMountpoint string   `json:"system_mountpoint"`
	EFIPartition     string   `json:"efi_partition"`
	EFILabel         string   `json:"efi_label"`
	HasEFI           bool     `json:"has_efi"`
	HostDisk         bool     `json:"host_disk"`
	CanBoot          bool     `json:"can_boot"`
	Readable         bool     `json:"readable"`
	Writable         bool     `json:"writable"`
	Reason           string   `json:"reason,omitempty"`
	Partitions       []string `json:"partitions,omitempty"`
}

// WindowsBootResult reports what a boot-from-physical-Windows attempt did.
type WindowsBootResult struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	Disk      string `json:"disk"`
	Partition string `json:"partition,omitempty"`
	LogFile   string `json:"log,omitempty"`
	PIDFile   string `json:"pidfile,omitempty"`
	PID       int    `json:"pid,omitempty"`
}

type windowsPartition struct {
	name       string
	path       string
	size       string
	partuuid   string
	fstype     string
	label      string
	mountpoint string
	parttype   string
	pkname     string
}

type windowsDiskInfo struct {
	disk  WindowsDisk
	parts []windowsPartition
}

// ListWindowsDisks enumerates physical disks with a Windows-looking NTFS
// partition. It is read-only and never triggers privilege escalation.
func (a *App) ListWindowsDisks() []WindowsDisk {
	disks := windowsInspectDisks()
	out := make([]WindowsDisk, 0, len(disks))
	for i := range disks {
		out = append(out, disks[i].disk)
	}
	return out
}

func windowsInspectDisks() []windowsDiskInfo {
	code, out := apfsRun([]string{"lsblk", "-J", "-o",
		"NAME,SIZE,FSTYPE,LABEL,MOUNTPOINT,TYPE,MODEL,PARTTYPE,PARTUUID,PTUUID,PKNAME"}, 30*time.Second)
	if code != 0 {
		return nil
	}
	var data struct {
		BlockDevices []map[string]any `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return nil
	}

	var result []windowsDiskInfo
	for _, dev := range data.BlockDevices {
		if strOf(dev["type"]) != "disk" {
			continue
		}
		name := strOf(dev["name"])
		if name == "" {
			continue
		}
		diskPath := "/dev/" + name

		parts := make([]windowsPartition, 0)
		for _, child := range toStringSlice(dev["children"]) {
			if strOf(child["type"]) != "part" {
				continue
			}
			partName := strOf(child["name"])
			if partName == "" {
				continue
			}
			parts = append(parts, windowsPartition{
				name:       partName,
				path:       "/dev/" + partName,
				size:       strOf(child["size"]),
				partuuid:   strOf(child["partuuid"]),
				fstype:     strings.ToLower(strings.TrimSpace(strOf(child["fstype"]))),
				label:      strOf(child["label"]),
				mountpoint: strOf(child["mountpoint"]),
				parttype:   strings.ToLower(strings.TrimSpace(strOf(child["parttype"]))),
				pkname:     strOf(child["pkname"]),
			})
		}
		if len(parts) == 0 {
			continue
		}

		system := windowsFindSystemPartition(parts)
		if system == nil {
			continue
		}
		efi := windowsFindEFIPartition(parts)

		hostMount := ""
		for _, p := range parts {
			if p.mountpoint != "" && windowsIsHostMount(p.mountpoint) {
				hostMount = p.mountpoint
				break
			}
		}

		reason := ""
		if hostMount != "" {
			reason = "host system disk (" + hostMount + ")"
		} else if efi == nil {
			reason = "no EFI system partition on this disk"
		}

		partNames := make([]string, 0, len(parts))
		for _, p := range parts {
			partNames = append(partNames, p.path)
		}

		d := WindowsDisk{
			Name:             name,
			Path:             diskPath,
			Size:             strOf(dev["size"]),
			Model:            strings.TrimSpace(strOf(dev["model"])),
			DiskUUID:         strOf(dev["ptuuid"]),
			SystemPartition:  system.path,
			SystemPartUUID:   system.partuuid,
			SystemLabel:      system.label,
			SystemSize:       system.size,
			SystemMountpoint: system.mountpoint,
			HasEFI:           efi != nil,
			HostDisk:         hostMount != "",
			CanBoot:          hostMount == "" && efi != nil,
			Readable:         apfsCanReadDevice(diskPath),
			Writable:         apfsCanWriteDevice(diskPath),
			Reason:           reason,
			Partitions:       partNames,
		}
		if efi != nil {
			d.EFIPartition = efi.path
			d.EFILabel = efi.label
		}
		result = append(result, windowsDiskInfo{disk: d, parts: parts})
	}
	return result
}

func windowsIsHostMount(mountpoint string) bool {
	mp := strings.TrimRight(mountpoint, "/")
	if mp == "" {
		mp = "/"
	}
	switch mp {
	case "/", "/boot", "/boot/efi", "/home":
		return true
	default:
		return false
	}
}

func windowsFindSystemPartition(parts []windowsPartition) *windowsPartition {
	var labelCandidate *windowsPartition
	for i := range parts {
		p := &parts[i]
		if p.fstype != "ntfs" {
			continue
		}
		if p.mountpoint != "" &&
			(windowsCIExists(p.mountpoint, "Windows", "System32") || windowsCIExists(p.mountpoint, "bootmgr")) {
			return p
		}
		if labelCandidate == nil {
			lower := strings.ToLower(p.label)
			if strings.Contains(lower, "windows") || strings.Contains(lower, "win10") ||
				strings.Contains(lower, "win11") || strings.Contains(lower, "system") ||
				(strings.Contains(lower, "win") && strings.Contains(lower, "home")) {
				labelCandidate = p
			}
		}
	}
	return labelCandidate
}

func windowsFindEFIPartition(parts []windowsPartition) *windowsPartition {
	for i := range parts {
		p := &parts[i]
		lowerLabel := strings.ToLower(p.label)
		isType := p.parttype == EFISystemPartitionGUID
		isMount := p.mountpoint == "/boot/efi"
		isLabel := lowerLabel == "esp" || strings.Contains(lowerLabel, "efi")
		if (isType || isMount || isLabel) &&
			(p.fstype == "vfat" || p.fstype == "fat" || p.fstype == "fat32") {
			return p
		}
	}
	return nil
}

// windowsCIExists walks a path case-insensitively, which matters for NTFS
// mounts whose case behaviour varies between ntfs3 and fuse/ntfs-3g.
func windowsCIExists(base string, elems ...string) bool {
	cur := base
	info, err := os.Stat(cur)
	if err != nil || !info.IsDir() {
		return false
	}
	for i, want := range elems {
		entries, readErr := os.ReadDir(cur)
		if readErr != nil {
			return false
		}
		found := ""
		for _, entry := range entries {
			if strings.EqualFold(entry.Name(), want) {
				found = entry.Name()
				break
			}
		}
		if found == "" {
			return false
		}
		cur = filepath.Join(cur, found)
		info, err = os.Stat(cur)
		if err != nil {
			return false
		}
		if i < len(elems)-1 && !info.IsDir() {
			return false
		}
	}
	return true
}

func windowsQuoteShellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func windowsIsMounted(mountpoint string) bool {
	code, _ := apfsRun([]string{"mountpoint", "-q", mountpoint}, 5*time.Second)
	return code == 0
}

func windowsFindPartition(parts []windowsPartition, path string) *windowsPartition {
	for i := range parts {
		if parts[i].path == path {
			return &parts[i]
		}
	}
	return nil
}

// windowsPrepareForBoot releases host mounts, grants block-device access and
// optionally creates the GPT-wrapped system partition device. Everything is
// combined into at most one privileged shell invocation so the user is not
// asked for a password repeatedly.
func windowsPrepareForBoot(parts []windowsPartition, user string, sys *windowsGPTSystem, vmDir string) error {
	remaining := make([]string, 0)
	aclTargets := make([]string, 0)
	for _, p := range parts {
		if p.mountpoint != "" {
			code, _ := apfsRun([]string{"udisksctl", "unmount", "-b", p.path}, 30*time.Second)
			if code != 0 || windowsIsMounted(p.mountpoint) {
				code, _ = apfsRun([]string{"umount", p.mountpoint}, 20*time.Second)
			}
			if code != 0 && windowsIsMounted(p.mountpoint) {
				remaining = append(remaining, p.mountpoint)
			}
		}
		if !apfsCanWriteDevice(p.path) {
			aclTargets = append(aclTargets, p.path)
		}
	}

	needDM := sys != nil
	dmPath := ""
	if needDM {
		dmPath = "/dev/mapper/" + sys.Name
	}
	if len(aclTargets) == 0 && len(remaining) == 0 && !needDM {
		return nil
	}

	commands := make([]string, 0)
	if len(aclTargets) > 0 {
		cmd := "setfacl -m u:" + user + ":rw"
		for _, path := range aclTargets {
			cmd += " " + windowsQuoteShellArg(path)
		}
		commands = append(commands, cmd)
	}
	for _, mountpoint := range remaining {
		commands = append(commands, "umount "+windowsQuoteShellArg(mountpoint))
	}
	if needDM {
		tableFinal := filepath.Join(filepath.Dir(sys.TableFile), "windows-win10.dmtable.final")
		backupOffset := (sys.TotalSectors - 33) * 512
		gpt := windowsQuoteShellArg(sys.GPTFile)
		commands = append(commands,
			"dmsetup remove "+windowsQuoteShellArg(sys.Name)+" >/dev/null 2>&1 || true",
			"for d in $(losetup -j "+gpt+" | cut -d: -f1); do losetup -d \"$d\" >/dev/null 2>&1 || true; done",
		)
		var sysPart *windowsPartition
		for i := range parts {
			if parts[i].fstype == "ntfs" {
				sysPart = &parts[i]
				break
			}
		}
		if sysPart != nil {
			hiberMarker := filepath.Join(vmDir, "windows-hiberfil-cleared.source")
			want := "hiberfix=2|" + sysPart.path
			ntfsMount := filepath.Join(vmDir, "win10-ntfs-mnt")
			hiberFile := filepath.Join(ntfsMount, "hiberfil.sys")
			q := windowsQuoteShellArg
			commands = append(commands,
				"mkdir -p "+q(ntfsMount),
				"ntfsfix -d "+q(sysPart.path)+" >/dev/null 2>&1 || true",
				"mount -t ntfs3 -o rw,noatime "+q(sysPart.path)+" "+q(ntfsMount)+" >/dev/null 2>&1 && { "+
					"rm -f "+q(hiberFile)+" >/dev/null 2>&1 || true; "+
					"umount "+q(ntfsMount)+" >/dev/null 2>&1 || true; echo '"+want+"' > "+q(hiberMarker)+"; } || { "+
					"ntfs-3g -o rw,noatime "+q(sysPart.path)+" "+q(ntfsMount)+" >/dev/null 2>&1 && { "+
					"rm -f "+q(hiberFile)+" >/dev/null 2>&1 || true; "+
					"umount "+q(ntfsMount)+" >/dev/null 2>&1 || true; echo '"+want+"' > "+q(hiberMarker)+"; } || true; }",
			)
		}
		commands = append(commands,
			"H=$(losetup --find --show --offset 0 --sizelimit 1048576 "+gpt+")",
			"B=$(losetup --find --show --offset "+fmt.Sprintf("%d", backupOffset)+" --sizelimit 16896 "+gpt+")",
			"sed -e 's|__WIN_GPT_HEADER__|'$H'|g' -e 's|__WIN_GPT_BACKUP__|'$B'|g' "+
				windowsQuoteShellArg(sys.TableFile)+" > "+windowsQuoteShellArg(tableFinal),
			"dmsetup create "+windowsQuoteShellArg(sys.Name)+" --table \"$(cat "+windowsQuoteShellArg(tableFinal)+")\"",
			"setfacl -m u:"+user+":rw "+windowsQuoteShellArg(dmPath),
		)
	}
	script := strings.Join(commands, " && ")
	code, out := apfsRun([]string{"pkexec", "sh", "-c", script}, 180*time.Second)
	if code != 0 {
		return fmt.Errorf("授权并准备 Windows 分区失败: %s", apfsTailString(out, 500))
	}
	for _, path := range aclTargets {
		if !apfsCanWriteDevice(path) {
			return fmt.Errorf("已授权但仍无法读写 %s", path)
		}
	}
	if needDM && !apfsCanWriteDevice(dmPath) {
		return fmt.Errorf("已授权但仍无法读写 %s", dmPath)
	}
	for _, mountpoint := range remaining {
		if windowsIsMounted(mountpoint) {
			return fmt.Errorf("挂载点仍被占用: %s", mountpoint)
		}
	}
	return nil
}

// windowsEnsureGPTESP copies the physical Windows ESP into a small local raw
// disk with a valid GPT. OpenCore can then map the loaded bootmgfw.efi image;
// a bare FAT partition without GPT produced "StartImage failed - No mapping".
func windowsEnsureGPTESP(vmDir, espPath string) (string, error) {
	code, sizeOut := apfsRun([]string{"blockdev", "--getsize64", espPath}, 10*time.Second)
	if code != 0 {
		return "", fmt.Errorf("无法读取 ESP 大小: %s", strings.TrimSpace(sizeOut))
	}
	size, convErr := strconv.ParseInt(strings.TrimSpace(sizeOut), 10, 64)
	if convErr != nil || size <= 0 {
		return "", fmt.Errorf("ESP 大小无效: %s", strings.TrimSpace(sizeOut))
	}

	out := filepath.Join(vmDir, "windows-esp-gpt.img")
	marker := filepath.Join(vmDir, "windows-esp-gpt.source")
	want := fmt.Sprintf("winespgpt=1|%s|%d", espPath, size)
	if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) == want {
		if _, err := os.Stat(out); err == nil {
			return out, nil
		}
	}

	tmp := out + ".tmp"
	_ = os.Remove(tmp)
	total := size + 2*1024*1024
	code, out2 := apfsRun([]string{"truncate", "-s", fmt.Sprintf("%d", total), tmp}, 20*time.Second)
	if code != 0 {
		return "", fmt.Errorf("创建 ESP 镜像失败: %s", strings.TrimSpace(out2))
	}
	code, out2 = apfsRun([]string{"sgdisk", "--clear", "--new=1:2048:0",
		"--typecode=1:EF00", "--change-name=1:ReimsWinESP", tmp}, 30*time.Second)
	if code != 0 {
		return "", fmt.Errorf("给 ESP 镜像写 GPT 失败: %s", apfsTailString(out2, 300))
	}
	code, out2 = apfsRun([]string{"dd", "if=" + espPath, "of=" + tmp,
		"bs=1M", "seek=1", "conv=notrunc", "status=none"}, 5*time.Minute)
	if code != 0 {
		return "", fmt.Errorf("复制 ESP 内容失败: %s", apfsTailString(out2, 300))
	}
	if err := os.Rename(tmp, out); err != nil {
		return "", fmt.Errorf("保存 ESP 镜像失败: %s", err)
	}
	_ = os.WriteFile(marker, []byte(want), 0o644)
	return out, nil
}

type windowsGPTSystem struct {
	Name         string
	TableFile    string
	GPTFile      string
	TotalSectors uint64
}

// windowsEnsureGPTSystem builds a sparse GPT shell for the physical Windows
// system partition and a device-mapper table that joins it with the real
// partition data. This preserves the original partition GUID, which BCD needs
// to locate winload.efi, without copying the multi-hundred-gigabyte partition.
func windowsEnsureGPTSystem(vmDir, systemPartition, diskUUID, partUUID string) (*windowsGPTSystem, error) {
	if partUUID == "" {
		code, uuidOut := apfsRun([]string{"lsblk", "-n", "-o", "PARTUUID", systemPartition}, 10*time.Second)
		partUUID = strings.TrimSpace(uuidOut)
		if code != 0 || partUUID == "" {
			return nil, fmt.Errorf("无法读取 Windows 分区 GUID: %s", partUUID)
		}
	}
	code, sizeOut := apfsRun([]string{"lsblk", "-b", "-n", "--nodeps", "-o", "SIZE", systemPartition}, 10*time.Second)
	if code != 0 {
		return nil, fmt.Errorf("无法读取 Windows 分区大小: %s", strings.TrimSpace(sizeOut))
	}
	sizeFields := strings.Fields(strings.TrimSpace(sizeOut))
	if len(sizeFields) == 0 {
		return nil, fmt.Errorf("Windows 分区大小无效: %s", strings.TrimSpace(sizeOut))
	}
	size, convErr := strconv.ParseUint(sizeFields[0], 10, 64)
	if convErr != nil || size < 512 {
		return nil, fmt.Errorf("Windows 分区大小无效: %s", strings.TrimSpace(sizeOut))
	}
	sectors := size / 512
	totalSectors := sectors + 2081
	endSector := sectors + 2047

	gptFile := filepath.Join(vmDir, "windows-win10-gpt.img")
	marker := filepath.Join(vmDir, "windows-win10-gpt.source")
	want := fmt.Sprintf("winsysgpt=3|%s|%s|%s|%d", systemPartition, diskUUID, partUUID, sectors)
	if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) == want {
		if _, err := os.Stat(gptFile); err != nil {
			_ = os.Remove(marker)
		} else {
			tableFile := filepath.Join(vmDir, "windows-win10.dmtable")
			table := fmt.Sprintf("0 2048 linear __WIN_GPT_HEADER__ 0\n2048 %d linear %s 0\n%d 33 linear __WIN_GPT_BACKUP__ 0\n",
				sectors, systemPartition, 2048+sectors)
			if err := os.WriteFile(tableFile, []byte(table), 0o600); err != nil {
				return nil, fmt.Errorf("写入分区映射表失败: %s", err)
			}
			return &windowsGPTSystem{Name: "reims-win10-gpt", TableFile: tableFile, GPTFile: gptFile, TotalSectors: totalSectors}, nil
		}
	}

	tmp := gptFile + ".tmp"
	_ = os.Remove(tmp)
	code, out := apfsRun([]string{"truncate", "-s", fmt.Sprintf("%d", totalSectors*512), tmp}, 30*time.Second)
	if code != 0 {
		return nil, fmt.Errorf("创建系统分区 GPT 壳失败: %s", strings.TrimSpace(out))
	}
	sgArgs := []string{"sgdisk", "--clear",
		fmt.Sprintf("--new=1:2048:%d", endSector),
		"--typecode=1:0700", "--partition-guid=1:" + partUUID}
	if diskUUID != "" {
		sgArgs = append(sgArgs, "--disk-guid="+diskUUID)
	}
	sgArgs = append(sgArgs, tmp)
	code, out = apfsRun(sgArgs, 30*time.Second)
	if code != 0 {
		return nil, fmt.Errorf("写入系统分区 GPT 失败: %s", apfsTailString(out, 300))
	}
	if err := os.Rename(tmp, gptFile); err != nil {
		return nil, fmt.Errorf("保存系统分区 GPT 壳失败: %s", err)
	}
	_ = os.WriteFile(marker, []byte(want), 0o644)

	tableFile := filepath.Join(vmDir, "windows-win10.dmtable")
	table := fmt.Sprintf("0 2048 linear __WIN_GPT_HEADER__ 0\n2048 %d linear %s 0\n%d 33 linear __WIN_GPT_BACKUP__ 0\n",
		sectors, systemPartition, 2048+sectors)
	if err := os.WriteFile(tableFile, []byte(table), 0o600); err != nil {
		return nil, fmt.Errorf("写入分区映射表失败: %s", err)
	}
	return &windowsGPTSystem{Name: "reims-win10-gpt", TableFile: tableFile, GPTFile: gptFile, TotalSectors: totalSectors}, nil
}

// BootWindowsDisk launches QEMU with only the Windows system partition and its
// ESP passed through as NVMe devices, using the VM's OpenCore image as boot source.
func (a *App) BootWindowsDisk(diskPath, systemPartition string) (WindowsBootResult, error) {
	if !partitionDeviceRe.MatchString(diskPath) {
		return WindowsBootResult{}, fmt.Errorf("磁盘路径不合法: %s", diskPath)
	}
	if systemPartition != "" && !partitionDeviceRe.MatchString(systemPartition) {
		return WindowsBootResult{}, fmt.Errorf("系统分区路径不合法: %s", systemPartition)
	}

	disks := windowsInspectDisks()
	var target *windowsDiskInfo
	for i := range disks {
		if disks[i].disk.Path == diskPath {
			target = &disks[i]
			break
		}
	}
	if target == nil {
		return WindowsBootResult{}, fmt.Errorf("未找到可启动的 Windows 磁盘: %s", diskPath)
	}
	if target.disk.HostDisk {
		return WindowsBootResult{}, fmt.Errorf("该磁盘承载 host 系统，不能直通")
	}
	if !target.disk.HasEFI || target.disk.SystemPartition == "" {
		return WindowsBootResult{}, fmt.Errorf("该磁盘缺少 ESP 或 Windows 系统分区")
	}
	if systemPartition != "" && systemPartition != target.disk.SystemPartition {
		return WindowsBootResult{}, fmt.Errorf("系统分区与检测到的 Windows 安装不一致")
	}
	systemPart := windowsFindPartition(target.parts, target.disk.SystemPartition)
	efiPart := windowsFindPartition(target.parts, target.disk.EFIPartition)
	if systemPart == nil || efiPart == nil {
		return WindowsBootResult{}, fmt.Errorf("找不到 Windows 系统分区或 ESP")
	}
	passParts := []windowsPartition{*systemPart, *efiPart}

	qemuPath, qemuImgPath, romPath, vmDir, ok := a.apfsRuntimePaths()
	_ = qemuImgPath
	if !ok {
		return WindowsBootResult{}, fmt.Errorf("找不到含 OpenCore/OVMF 的 VM 或定制版 QEMU")
	}

	sysGPT, err := windowsEnsureGPTSystem(vmDir, systemPart.path, target.disk.DiskUUID, systemPart.partuuid)
	if err != nil {
		return WindowsBootResult{}, err
	}
	if err := windowsPrepareForBoot(passParts, apfsCurrentUser(), sysGPT, vmDir); err != nil {
		return WindowsBootResult{}, err
	}
	systemDevice := "/dev/mapper/" + sysGPT.Name

	pidFile := filepath.Join(vmDir, "windows-boot.pid")
	if data, err := os.ReadFile(pidFile); err == nil {
		var pid int
		if _, convErr := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); convErr == nil && pid > 0 {
			if err := a.checkProcess(pid); err == nil {
				return WindowsBootResult{}, fmt.Errorf("Windows 物理盘似乎已在运行（pid %d），请先停止", pid)
			}
		}
		_ = os.Remove(pidFile)
	}

	logDir := filepath.Join(vmDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return WindowsBootResult{}, fmt.Errorf("无法创建日志目录: %s", err)
	}
	logFile := filepath.Join(logDir, "windows-boot.log")

	opencoreSrc := filepath.Join(vmDir, "opencore.qcow2")
	opencoreImage := filepath.Join(vmDir, "opencore-windows.qcow2")
	if err := apfsCopyIfChanged(opencoreSrc, opencoreImage); err != nil {
		return WindowsBootResult{}, fmt.Errorf("准备 Windows 启动 OpenCore 镜像失败: %s", err)
	}
	ovmfVars := filepath.Join(vmDir, "OVMF_VARS-windows.fd")
	if err := apfsCopyIfChanged(filepath.Join(vmDir, "OVMF_VARS.fd"), ovmfVars); err != nil {
		return WindowsBootResult{}, fmt.Errorf("准备 Windows 启动的 OVMF 变量失败: %s", err)
	}
	espImage, err := windowsEnsureGPTESP(vmDir, efiPart.path)
	if err != nil {
		return WindowsBootResult{}, err
	}

	cmd := a.windowsQemuCommand(qemuPath, vmDir, romPath, systemDevice, espImage, opencoreImage, pidFile, ovmfVars)
	logFd, err := os.OpenFile(logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return WindowsBootResult{}, fmt.Errorf("无法打开日志文件: %s", err)
	}
	defer logFd.Close()
	fmt.Fprintf(logFd, "\n---- reims-vgpu Windows partition boot %s (GPT-wrapped) + ESP %s ----\n", systemDevice, espImage)

	cmd.Stdout = logFd
	cmd.Stderr = logFd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return WindowsBootResult{}, fmt.Errorf("无法启动 QEMU: %s", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		tail := apfsTailFile(logFile, 600)
		if waitErr != nil {
			return WindowsBootResult{}, fmt.Errorf("QEMU 启动后立即退出: %v: %s", waitErr, tail)
		}
		return WindowsBootResult{}, fmt.Errorf("QEMU 启动后立即退出: %s", tail)
	case <-time.After(time.Second):
	}

	return WindowsBootResult{
		OK:        true,
		Message:   fmt.Sprintf("正在从 %s 启动 Windows（GPT 保留 GUID 的系统分区 + GPT ESP + OpenCore）", systemDevice),
		Disk:      diskPath,
		Partition: target.disk.SystemPartition,
		LogFile:   logFile,
		PIDFile:   pidFile,
		PID:       cmd.Process.Pid,
	}, nil
}

func (a *App) windowsQemuCommand(qemuPath, vmDir, romPath, systemPartition, efiPartition, opencoreImage, pidFile, ovmfVars string) *exec.Cmd {
	cpus := 4
	memoryMIB := 8192
	mac := "52:54:00:76:ec:9d"

	if cfgData, err := os.ReadFile(filepath.Join(vmDir, "vm.toml")); err == nil {
		var vmc struct {
			CPUs      int    `toml:"cpus"`
			MemoryMIB int    `toml:"memory_mib"`
			MAC       string `toml:"mac"`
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
		"-name", "windows-boot",
		"-machine", "q35,sata=off,memory-backend=ram,dump-guest-core=off,max-ram-below-4g=1G",
		"-object", fmt.Sprintf("memory-backend-memfd,id=ram,size=%dM,share=on,prealloc=on,prealloc-threads=%d",
			memoryMIB, min(cpus, 8)),
		"-accel", "kvm",
		"-m", fmt.Sprintf("%dM", memoryMIB),
		"-cpu", "Skylake-Client-noTSX-IBRS,kvm=on,vendor=GenuineIntel,+invtsc,+ssse3,+sse4.2,+popcnt,+avx,+aes,+xsave,+xsaveopt,check",
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", cpus, cpus),
		"-global", "ICH9-LPC.acpi-pci-hotplug-with-bridge-support=off",
		"-global", "ICH9-LPC.disable_s3=1",
		"-rtc", "base=localtime",
		"-device", "pcie-root-port,bus=pcie.0,addr=0x1,slot=1,speed=16,width=32",
		"-drive", "if=pflash,format=raw,readonly=on,file=" + filepath.Join(vmDir, "OVMF_CODE.fd"),
		"-drive", "if=pflash,format=raw,file=" + ovmfVars,
		"-smbios", "type=2",
		"-smbios", "type=16,error_correction=3",
		"-smbios", "type=17,speed=2666,memory_type=26,slots=4,form_factor=13",
		"-device", "ich9-ahci,id=sata,addr=0x2",
		"-drive", "id=opencore,if=none,format=qcow2,file=" + opencoreImage + ",snapshot=on",
		"-device", "ide-hd,bus=sata.2,drive=opencore,bootindex=1",
		"-drive", "id=win,if=none,format=raw,file=" + systemPartition + ",cache=none",
		"-device", "nvme,drive=win,serial=reims-win10,addr=0xa",
		"-drive", "id=winesp,if=none,format=raw,file=" + efiPartition + ",cache=none",
		"-device", "nvme,drive=winesp,serial=reims-winesp,addr=0xc",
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
	}

	cmd := exec.Command(qemuPath, args...)
	env := os.Environ()
	env = removeEnv(env, "REIMS_VGPU_WINDOW")
	env = setEnv(env, "REIMS_VGPU_LOG", "warn")
	cmd.Env = env
	return cmd
}
