package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// Linux raw-disk boot: run a Linux system that lives on an external drive
// (USB disk / removable SSD) directly, passing the physical block device
// through to QEMU. Writes land on the physical disk immediately (no qcow2
// overlay, no snapshot), so data is persistent across boots.
//
// Safety model, mirroring the APFS / Windows physical-boot flows:
//   - a partition that carries the host's /, /boot, /boot/efi or /home (or
//     the app's data root) can never be passed through;
//   - a partition mounted anywhere else is unmounted before boot;
//   - the current user needs read/write access to the device; when missing,
//     a polkit-authorized setfacl grants it (same as APFS boot).

// LinuxRawDisk is one physical disk or partition a Linux system could live on.
type LinuxRawDisk struct {
	Name       string `json:"name"`   // e.g. "sdc" or "sdc1"
	Disk       string `json:"disk"`   // parent disk name; equals Name for whole-disk entries
	Path       string `json:"path"`   // /dev/sdc or /dev/sdc1
	Size       string `json:"size"`   // human-readable size from lsblk
	FSType     string `json:"fstype"` // filesystem of a partition, "" for a whole disk
	Label      string `json:"label"`
	Mountpoint string `json:"mountpoint"`
	Model      string `json:"model"`     // disk model string
	IsDisk     bool   `json:"is_disk"`   // whole-disk entry (boots via its own bootloader)
	Removable  bool   `json:"removable"` // removable or hotplug device
	HostUsed   string `json:"host_used"` // mountpoint it serves for the host, "" when passable
	Mounted    bool   `json:"mounted"`   // mounted somewhere by the host right now
	Readable   bool   `json:"readable"`
	Writable   bool   `json:"writable"`
	BootHint   string `json:"boot_hint"` // "bios", "uefi" or "unknown"
	HasChild   bool   `json:"has_child"` // disk entry has partitions
	OSID       string `json:"os_id"`     // detected distro id, "" when unknown
	OSName     string `json:"os_name"`   // detected display name, e.g. "Ubuntu 24.04 LTS"
}

// linuxRawHostUseTargets are the mountpoints a partition must not serve.
var linuxRawHostUseTargets = []string{"/", "/boot", "/boot/efi", "/home"}

// ListLinuxRawDisks enumerates physical disks (excluding loop devices) and
// their partitions, marking which are safe to boot a Linux system from.
func (a *App) ListLinuxRawDisks() []LinuxRawDisk {
	code, out := apfsRun([]string{"lsblk", "-J", "-o",
		"NAME,SIZE,FSTYPE,LABEL,MOUNTPOINT,TYPE,MODEL,PKNAME,PARTTYPE,RM,HOTPLUG"}, 30*time.Second)
	if code != 0 {
		return nil
	}
	var data struct {
		BlockDevices []map[string]any `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(out), &data); err != nil {
		return nil
	}
	// The device that carries the app's data root is off-limits even when the
	// data root is not one of the four standard mountpoints above.
	cfg := a.runtimeConfig()
	dataRootSource := linuxRawMountSource(cfg.XDGDataDir())

	var result []LinuxRawDisk
	for _, dev := range data.BlockDevices {
		if strOf(dev["type"]) != "disk" || strOf(dev["name"]) == "" {
			continue
		}
		diskName := strOf(dev["name"])
		removable := strOf(dev["rm"]) == "1" || strOf(dev["hotplug"]) == "1" ||
			linuxRawSysRemovable(diskName)
		diskPath := "/dev/" + diskName

		var childParts []LinuxRawDisk
		diskHostUsed := ""
		diskMounted := false
		bootHint := "unknown"
		hasChild := false
		diskOS := linuxOSInfo{}
		for _, part := range toStringSlice(dev["children"]) {
			if strOf(part["type"]) != "part" {
				continue
			}
			hasChild = true
			partName := strOf(part["name"])
			if partName == "" {
				continue
			}
			partPath := "/dev/" + partName
			mount := strOf(part["mountpoint"])
			p := LinuxRawDisk{
				Name:       partName,
				Disk:       diskName,
				Path:       partPath,
				Size:       strOf(part["size"]),
				FSType:     strOf(part["fstype"]),
				Label:      strOf(part["label"]),
				Mountpoint: mount,
				Model:      strings.TrimSpace(strOf(dev["model"])),
				Removable:  removable,
				Readable:   apfsCanReadDevice(partPath),
				Writable:   apfsCanWriteDevice(partPath),
			}
			p.HostUsed = linuxRawPartitionHostUse(partPath, mount, dataRootSource)
			if p.HostUsed != "" {
				diskHostUsed = p.HostUsed
			}
			p.Mounted = mount != ""
			if mount != "" {
				diskMounted = true
			}
			if osInfo := linuxOSProbePartition(partPath, strOf(part["fstype"]), mount, strOf(part["label"]), p.HostUsed); osInfo.ID != "" {
				p.OSID, p.OSName = osInfo.ID, osInfo.Name
				if diskOS.ID == "" {
					diskOS = osInfo
				}
			}
			ptype := strings.ToLower(strOf(part["parttype"]))
			if ptype == EFISystemPartitionGUID ||
				((strOf(part["fstype"]) == "vfat" || strOf(part["fstype"]) == "fat32") &&
					strings.Contains(strings.ToLower(strOf(part["label"])), "efi")) {
				if bootHint == "unknown" {
					bootHint = "uefi"
				}
			} else if linuxRawMBRBootPartType(ptype) {
				if bootHint == "unknown" {
					bootHint = "bios"
				}
			}
			childParts = append(childParts, p)
		}

		// If any partition serves the host, the whole disk is off-limits: a
		// bootloader on the disk could otherwise grab a shared device.
		if diskHostUsed != "" {
			continue
		}
		diskEntry := LinuxRawDisk{
			Name:      diskName,
			Disk:      diskName,
			Path:      diskPath,
			Size:      strOf(dev["size"]),
			Model:     strings.TrimSpace(strOf(dev["model"])),
			IsDisk:    true,
			Removable: removable,
			Mounted:   diskMounted,
			Readable:  apfsCanReadDevice(diskPath),
			Writable:  apfsCanWriteDevice(diskPath),
		}
		if hasChild {
			diskEntry.BootHint = bootHint
			diskEntry.HasChild = true
		}
		diskEntry.OSID, diskEntry.OSName = diskOS.ID, diskOS.Name
		result = append(result, diskEntry)
		for i := range childParts {
			result = append(result, childParts[i])
		}
	}
	return result
}

// linuxRawPartitionHostUse returns the mountpoint a partition serves for the
// host (/, /boot, /boot/efi, /home, swap, or the data root), or "" when it
// may be passed through. A partition mounted anywhere else is reported
// separately by its Mounted flag.
func linuxRawPartitionHostUse(partPath, mountpoint, dataRootSource string) string {
	if mountpoint != "" {
		for _, target := range linuxRawHostUseTargets {
			if mountpoint == target {
				return target
			}
		}
		if strings.HasPrefix(mountpoint, "[") && strings.HasSuffix(mountpoint, "]") {
			return "swap"
		}
	}
	if dataRootSource != "" && partPath == dataRootSource {
		return "data-root"
	}
	return ""
}

// linuxRawMountSource resolves the block device that carries path.
func linuxRawMountSource(path string) string {
	code, out := apfsRun([]string{"findmnt", "-n", "-o", "SOURCE", path}, 10*time.Second)
	if code != 0 {
		return ""
	}
	src := strings.TrimSpace(strings.Split(out, "\n")[0])
	if src == "" || strings.HasPrefix(src, "/dev/mapper/") || strings.HasPrefix(src, "UUID=") {
		return ""
	}
	return src
}

func linuxRawSysRemovable(name string) bool {
	data, err := os.ReadFile(filepath.Join("/sys/class/block", name, "removable"))
	return err == nil && strings.TrimSpace(string(data)) == "1"
}

// linuxRawMBRBootPartType reports whether an MBR partition type holds a Linux
// boot/root filesystem (83, 82 swap, 8e LVM) rather than e.g. NTFS/exFAT.
func linuxRawMBRBootPartType(ptype string) bool {
	switch ptype {
	case "0x83", "0x82", "0x8e":
		return true
	}
	return false
}

// linuxRawDetectBootHint inspects the partition table of a disk and returns
// "uefi" when an EFI System Partition is present, "bios" when the partitions
// look like a legacy MBR Linux install, and "unknown" otherwise.
func linuxRawDetectBootHint(diskPath string) string {
	// FSTYPE,PARTTYPE only: with -r an empty middle column collapses and would
	// shift the fields, so keep the column set minimal.
	code, out := apfsRun([]string{"lsblk", "-n", "-r", "-o", "FSTYPE,PARTTYPE", diskPath}, 10*time.Second)
	if code != 0 {
		return "unknown"
	}
	hint := "unknown"
	for _, row := range strings.Split(out, "\n") {
		cols := strings.Fields(row)
		if len(cols) == 0 {
			continue
		}
		fstype := strings.ToLower(cols[0])
		ptype := ""
		if len(cols) > 1 {
			ptype = strings.ToLower(cols[1])
		}
		if ptype == EFISystemPartitionGUID || fstype == "vfat" || fstype == "fat32" {
			return "uefi"
		}
		if linuxRawMBRBootPartType(ptype) && hint == "unknown" {
			hint = "bios"
		}
	}
	return hint
}

// CreateLinuxRawVM registers a VM that boots a Linux system directly from one
// or more physical block devices (an external drive, or several of its
// partitions). No disk image is created: QEMU opens the raw devices and every
// write lands on the physical disk. Multiple devices let a UEFI install boot
// from its EFI System Partition while its root partition is passed through as
// a second disk.
func (a *App) CreateLinuxRawVM(name string, diskPaths []string, firmware string, cpus, memoryMiB int) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if !windowsVMNameRe.MatchString(name) {
		return fmt.Errorf("虚拟机名称不合法，只允许字母、数字、点、下划线和连字符")
	}
	// Normalize and validate every device; de-duplicate while preserving order.
	seen := map[string]bool{}
	clean := make([]string, 0, len(diskPaths))
	for _, p := range diskPaths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if !partitionDeviceRe.MatchString(p) {
			return fmt.Errorf("设备路径不合法: %s", p)
		}
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return fmt.Errorf("找不到物理设备: %s", p)
		}
		clean = append(clean, p)
	}
	if len(clean) == 0 {
		return fmt.Errorf("请至少选择一个物理设备（整盘或分区）")
	}
	diskPath := clean[0]
	cfg := a.runtimeConfig()
	if findLinuxVMDir(cfg, name) != "" {
		return fmt.Errorf("虚拟机已存在: %s", name)
	}
	vmDir := linuxVMDirFor(cfg, "linux", name)

	// Resolve display metadata from the device listing (first device wins).
	var diskName, diskSize, diskModel, bootHint string
	for _, d := range a.ListLinuxRawDisks() {
		if d.Path != diskPath {
			continue
		}
		diskName, diskSize, diskModel, bootHint = d.Disk, d.Size, d.Model, d.BootHint
		if !d.IsDisk {
			diskName = d.Name
		}
		break
	}
	if diskName == "" {
		diskName = strings.TrimPrefix(diskPath, "/dev/")
	}
	if bootHint == "unknown" || bootHint == "" {
		bootHint = linuxRawDetectBootHint(diskPath)
	}

	firmware = strings.ToLower(strings.TrimSpace(firmware))
	switch firmware {
	case "bios", "uefi":
	case "", "auto":
		firmware = "" // auto: resolved at boot from the detected hint
	default:
		return fmt.Errorf("固件类型不合法: %s", firmware)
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

	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return err
	}
	fail := func(err error) error {
		_ = os.RemoveAll(vmDir)
		return err
	}
	if err := os.MkdirAll(filepath.Join(vmDir, "logs"), 0o755); err != nil {
		return fail(err)
	}
	conf := linuxVMConfig{
		Family: "linux", CPUs: cpus, MemoryMiB: memoryMiB,
		Resolution: linuxDefaultResolution, Displays: 1, NetworkMode: "nat",
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		Installed:    true, // the system is already installed on the drive
		RawDisk:      diskPath,
		RawDisks:     clean,
		RawDiskID:    linuxRawStableID(diskPath),
		RawDiskName:  diskName,
		RawDiskSize:  diskSize,
		RawDiskModel: diskModel,
		Firmware:     firmware,
		BootHint:     bootHint,
	}
	if osInfo := linuxOSProbeCached(diskPath); osInfo.ID != "" {
		conf.OSID, conf.OSName = osInfo.ID, osInfo.Name
	}
	data, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		return fail(err)
	}
	// The reims-ctl descriptor names the first physical device as the system
	// disk so reims-ctl list can parse and register the directory (booting
	// still goes through startLinuxVM, which honors RawDisks).
	if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte(linuxRawVMTOML(name, cpus, memoryMiB, linuxDefaultResolution, diskPath)), 0o644); err != nil {
		return fail(err)
	}
	if _, err := reims.RegisterVMDirectory(cfg.DataRoot, vmDir); err != nil {
		return fail(err)
	}
	a.emitLog("linux-vm", "Created raw-disk Linux VM "+name+" on "+strings.Join(clean, ", "))
	return nil
}

// linuxRawVMTOML is the reims-ctl-compatible descriptor for a raw-disk Linux
// guest: the system disk is the physical device itself.
func linuxRawVMTOML(name string, cpus, memoryMiB int, resolution, diskPath string) string {
	if strings.TrimSpace(resolution) == "" {
		resolution = linuxDefaultResolution
	}
	return fmt.Sprintf(`name = %q
profile = "q35-x86_64"
cpus = %d
memory_mib = %d
disk = %q
disk_format = "raw"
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
`, name, cpus, memoryMiB, diskPath, resolution)
}

// linuxRawStableID maps a /dev/sdX device to a stable /dev/disk/by-id path
// (USB/ATA serial symlink) so the VM keeps pointing at the same physical
// drive when device letters shift after a replug. Returns "" when no by-id
// link exists for the device.
func linuxRawStableID(devPath string) string {
	entries, err := os.ReadDir("/dev/disk/by-id")
	if err != nil {
		return ""
	}
	linkFor := func(e os.DirEntry) string {
		target, err := os.Readlink(filepath.Join("/dev/disk/by-id", e.Name()))
		if err != nil {
			return ""
		}
		return filepath.Base(target)
	}
	devBase := filepath.Base(devPath)
	best := ""
	for _, e := range entries {
		name := e.Name()
		if strings.Contains(name, "-part") {
			continue
		}
		if linkFor(e) != devBase {
			continue
		}
		lower := strings.ToLower(name)
		switch {
		case strings.HasPrefix(lower, "usb-"):
			return filepath.Join("/dev/disk/by-id", name) // USB serial is the most specific
		case strings.HasPrefix(lower, "ata-") && best == "":
			best = filepath.Join("/dev/disk/by-id", name)
		case strings.HasPrefix(lower, "scsi-") && best == "":
			best = filepath.Join("/dev/disk/by-id", name)
		}
	}
	return best
}

// linuxRawResolveID maps a stored by-id path back to the current device node.
func linuxRawResolveID(idPath string) (string, error) {
	if !strings.HasPrefix(idPath, "/dev/disk/by-id/") || strings.ContainsAny(idPath, " \t") {
		return "", fmt.Errorf("无效的设备标识: %s", idPath)
	}
	resolved, err := filepath.EvalSymlinks(idPath)
	if err != nil {
		return "", fmt.Errorf("找不到移动硬盘（%s），请确认已连接", filepath.Base(idPath))
	}
	return resolved, nil
}

// linuxRawDisksOf returns the passthrough device list of a VM config,
// falling back to the single RawDisk field for configs written before
// multi-partition passthrough was added.
func linuxRawDisksOf(conf linuxVMConfig) []string {
	if len(conf.RawDisks) > 0 {
		out := make([]string, 0, len(conf.RawDisks))
		for _, d := range conf.RawDisks {
			if d = strings.TrimSpace(d); d != "" {
				out = append(out, d)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if raw := strings.TrimSpace(conf.RawDisk); raw != "" {
		return []string{raw}
	}
	return nil
}

// linuxRawDiskInHostUse re-checks at boot time: the disk must not serve /,
// /boot, /boot/efi, /home or the data root, and must not be mounted.
func (a *App) linuxRawDiskInHostUse(diskPath string) string {
	cfg := a.runtimeConfig()
	dataRootSource := linuxRawMountSource(cfg.XDGDataDir())
	code, out := apfsRun([]string{"lsblk", "-n", "-r", "-o", "NAME,MOUNTPOINT", diskPath}, 10*time.Second)
	if code != 0 {
		return ""
	}
	rows := strings.Split(out, "\n")
	for _, row := range rows {
		fields := strings.Fields(row)
		if len(fields) == 0 {
			continue
		}
		dev := "/dev/" + fields[0]
		mount := ""
		if len(fields) > 1 {
			mount = fields[1]
		}
		if used := linuxRawPartitionHostUse(dev, mount, dataRootSource); used != "" {
			return used
		}
	}
	return ""
}

// linuxRawUnmountDisk unmounts every mounted partition of the disk (whole
// disk or single partition). GUI mounts under ~/mnt/partitions are unmounted
// with the rest; a plain umount is tried first, then udisksctl.
func linuxRawUnmountDisk(diskPath string) error {
	code, out := apfsRun([]string{"lsblk", "-n", "-r", "-o", "NAME,MOUNTPOINT", diskPath}, 10*time.Second)
	if code != 0 {
		return fmt.Errorf("读取设备挂载状态失败: %s", strings.TrimSpace(out))
	}
	for _, row := range strings.Split(out, "\n") {
		fields := strings.Fields(row)
		if len(fields) < 2 || fields[1] == "" {
			continue
		}
		dev := "/dev/" + fields[0]
		mount := fields[1]
		if code2, out2 := apfsRun([]string{"umount", mount}, 30*time.Second); code2 != 0 {
			if code3, out3 := apfsRun([]string{"udisksctl", "unmount", "-b", dev}, 30*time.Second); code3 != 0 {
				return fmt.Errorf("无法卸载 %s（%s），请先关闭占用它的程序: %s", dev, mount, strings.TrimSpace(out2+out3))
			}
		}
	}
	return nil
}

// linuxRawGrantDevice grants the current user read/write access to the block
// device through a polkit-authorized setfacl, the same path APFS boot uses.
func linuxRawGrantDevice(devicePath string) error {
	if apfsCanWriteDevice(devicePath) {
		return nil
	}
	user := apfsCurrentUser()
	code, out := apfsRun([]string{"pkexec", "setfacl", "-m", "u:" + user + ":rw", devicePath}, 120*time.Second)
	if code != 0 {
		return fmt.Errorf("授权读写 %s 失败: %s", devicePath, strings.TrimSpace(out))
	}
	if !apfsCanWriteDevice(devicePath) {
		return fmt.Errorf("已授权但仍无法读写 %s", devicePath)
	}
	return nil
}
