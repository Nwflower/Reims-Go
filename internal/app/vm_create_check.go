package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

// VMCreateCheckItem is one preflight check for creating a virtual machine.
// Level is "error" (blocks creation), "warn" (creation allowed with reduced
// performance or a caveat), or "" (informational pass).
type VMCreateCheckItem struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Level   string `json:"level,omitempty"`
	Message string `json:"message"`
}

// VMCreateCheckReport is the result of the preflight check shown before a VM
// is created. CanCreate is true when no item has level "error".
type VMCreateCheckReport struct {
	CanCreate bool                `json:"can_create"`
	Checks    []VMCreateCheckItem `json:"checks"`
}

func (r *VMCreateCheckReport) add(key, label string, ok bool, level, message string) {
	r.Checks = append(r.Checks, VMCreateCheckItem{
		Key: key, Label: label, OK: ok, Level: level, Message: message,
	})
	if !ok && level == "error" {
		r.CanCreate = false
	}
}

// CheckVMCreate validates the environment and parameters for creating a VM on
// any guest family (Linux, Windows, Android, iOS). It is read-only: it never
// creates directories, disks, or registrations. The UI calls it before showing
// the create result so a missing prerequisite produces an explicit reason
// instead of an unresponsive button.
func (a *App) CheckVMCreate(name, imageID, isoPath, family string, cpus, memoryMiB, diskGB int) VMCreateCheckReport {
	rep := VMCreateCheckReport{CanCreate: true}
	add := rep.add

	// 1. Writable data root.
	if err := a.requireWritableDataRoot(); err != nil {
		add("data_root", "数据目录", false, "error", err.Error())
	} else {
		cfg := a.runtimeConfig()
		root := linuxVMRoot(cfg)
		if err := os.MkdirAll(root, 0o755); err != nil {
			add("data_root", "数据目录", false, "error", "无法创建虚拟机目录: "+err.Error())
		} else {
			add("data_root", "数据目录", true, "", root)
		}
	}

	// 2. Name syntax and uniqueness across all families.
	name = strings.TrimSpace(name)
	cleanName := name
	if cleanName == "" {
		add("name", "虚拟机名称", false, "error", "请填写虚拟机名称")
	} else if !windowsVMNameRe.MatchString(cleanName) {
		add("name", "虚拟机名称", false, "error", "只允许字母、数字、点、下划线和连字符")
	} else if a.runtimeConfig().DataRoot != "" && findLinuxVMDir(a.runtimeConfig(), cleanName) != "" {
		add("name", "虚拟机名称", false, "error", "虚拟机已存在: "+cleanName)
	} else {
		add("name", "虚拟机名称", true, "", cleanName)
	}

	// 3. Requested family and media compatibility.
	requestedFamily := strings.ToLower(strings.TrimSpace(family))
	switch requestedFamily {
	case driver.GuestFamilyIOS, driver.GuestFamilyWindows, driver.GuestFamilyLinux, driver.GuestFamilyAndroid:
	default:
		requestedFamily = ""
	}
	imageID = strings.TrimSpace(imageID)
	localISO := strings.TrimSpace(isoPath)
	cfg := a.runtimeConfig()
	var iso string
	resolvedFamily := requestedFamily
	switch {
	case localISO != "":
		abs, err := filepath.Abs(localISO)
		if err != nil {
			add("image", "安装镜像", false, "error", "无法解析镜像路径: "+err.Error())
			return rep
		}
		st, err := os.Stat(abs)
		if err != nil {
			add("image", "安装镜像", false, "error", "找不到本地镜像文件: "+abs)
			return rep
		}
		if st.IsDir() || st.Size() <= 0 {
			add("image", "安装镜像", false, "error", "本地镜像无效: "+abs)
			return rep
		}
		lower := strings.ToLower(abs)
		if !strings.HasSuffix(lower, ".iso") && !strings.HasSuffix(lower, ".ipsw") {
			add("image", "安装镜像", false, "error", "请选择 .iso 或 .ipsw 镜像文件")
			return rep
		}
		iso = abs
		add("image", "安装镜像", true, "", fmt.Sprintf("%s (%.0f MiB)", filepath.Base(abs), float64(st.Size())/(1<<20)))
		if requestedFamily == driver.GuestFamilyIOS && !strings.HasSuffix(lower, ".ipsw") {
			add("family", "系统匹配", false, "error", "iOS 虚拟机请使用 .ipsw 固件镜像")
		} else if requestedFamily != "" && requestedFamily != driver.GuestFamilyIOS && strings.HasSuffix(lower, ".ipsw") {
			add("family", "系统匹配", false, "error", ".ipsw 固件仅用于 iOS 虚拟机")
		}
	case imageID != "":
		if image, ok := linuxImageByID(imageID); ok {
			path := linuxISOPath(cfg, image)
			if st, err := os.Stat(path); err != nil || st.Size() <= 0 {
				add("image", "安装镜像", false, "error", "镜像尚未下载完成: "+image.Name)
				return rep
			}
			iso = path
			add("image", "安装镜像", true, "", fmt.Sprintf("%s · %s", image.Name, image.Version))
			compatible := image.Family == requestedFamily ||
				(requestedFamily == driver.GuestFamilyLinux && image.Family == driver.GuestFamilyAndroid)
			if requestedFamily != "" && !compatible {
				add("family", "系统匹配", false, "error", fmt.Sprintf("镜像 %s 属于 %s 系统，不能在当前页面创建", image.Name, image.Family))
			} else if resolvedFamily == "" {
				resolvedFamily = image.Family
			}
		} else if image, ok := windowsImageByID(imageID); ok {
			path := windowsISOPath(cfg, image)
			if st, err := os.Stat(path); err != nil || st.Size() <= 0 {
				add("image", "安装镜像", false, "error", "镜像尚未下载完成: "+image.Name)
				return rep
			}
			iso = path
			add("image", "安装镜像", true, "", fmt.Sprintf("%s · %s", image.Name, image.Version))
			resolvedFamily = driver.GuestFamilyWindows
			// The Windows page boots via OVMF + reims-vgpu ROM from the runtime.
			_, _, romPath, sourceVMDir, ok := a.apfsRuntimePaths()
			if !ok || romPath == "" || sourceVMDir == "" {
				add("runtime", "Windows 运行时", false, "error", "找不到含 OVMF / reims-vgpu ROM 的运行时")
			} else {
				add("runtime", "Windows 运行时", true, "", "OVMF / reims-vgpu ROM 可用")
			}
		} else {
			add("image", "安装镜像", false, "error", "未知的镜像: "+imageID)
			return rep
		}
	default:
		add("image", "安装镜像", false, "error", "请先下载内置镜像或选择一个本地镜像")
	}

	// 4. QEMU binaries required to create/boot the disk.
	qemuPath, qemuImgPath := linuxQEMUPaths(a)
	if resolvedFamily == driver.GuestFamilyIOS {
		qemuPath = linuxIOSQEMUPath(a)
	}
	if qemuImgPath == "" {
		add("qemu_img", "qemu-img", false, "error", "找不到 qemu-img，无法创建虚拟磁盘")
	} else {
		add("qemu_img", "qemu-img", true, "", qemuImgPath)
	}
	if qemuPath == "" {
		add("qemu", "QEMU", false, "error", "找不到 QEMU 可执行文件")
	} else {
		add("qemu", "QEMU", true, "", qemuPath)
	}

	// 5. Free disk space for the virtual disk (qcow2 grows as the guest writes).
	if diskGB < 8 {
		diskGB = 20
	}
	targetDir := linuxVMRoot(cfg)
	if cleanName != "" && resolvedFamily != "" {
		targetDir = linuxVMDirFor(cfg, resolvedFamily, cleanName)
	}
	if freeBytes, ok := host.FreeDiskBytesAt(targetDir); ok {
		freeGB := float64(freeBytes) / (1 << 30)
		needGB := float64(diskGB)
		switch {
		case freeGB < needGB:
			add("disk", "磁盘空间", false, "error", fmt.Sprintf("可用空间 %.1f GiB 小于虚拟磁盘 %d GiB", freeGB, diskGB))
		case freeGB < needGB*1.5:
			add("disk", "磁盘空间", true, "warn", fmt.Sprintf("可用空间 %.1f GiB 偏紧，建议至少 %.0f GiB", freeGB, needGB*1.5))
		default:
			add("disk", "磁盘空间", true, "", fmt.Sprintf("可用 %.1f GiB / 需要 %d GiB", freeGB, diskGB))
		}
	}

	// 6. KVM acceleration on Linux hosts (iOS on x86 uses TCG regardless).
	if runtime.GOOS == "linux" && resolvedFamily != driver.GuestFamilyIOS {
		if st, err := os.Stat("/dev/kvm"); err != nil {
			add("kvm", "KVM 加速", true, "warn", "未检测到 /dev/kvm，虚拟机将以软件模拟运行（较慢）")
		} else if st.Mode()&os.ModeCharDevice == 0 {
			add("kvm", "KVM 加速", true, "warn", "/dev/kvm 不是字符设备，可能无法硬件加速")
		} else {
			add("kvm", "KVM 加速", true, "", "/dev/kvm 可用")
		}
	}

	// 7. CPU / memory sanity.
	if cpus < 1 {
		cpus = 2
	}
	if cpus > 8 {
		cpus = 8
	}
	if memoryMiB < 512 {
		memoryMiB = 2048
	}
	add("resources", "资源配置", true, "", fmt.Sprintf("%d vCPU · %d MiB 内存 · %d GiB 磁盘", cpus, memoryMiB, diskGB))
	_ = iso
	return rep
}

// linuxVMDiskIsEFI reports whether a VM's qcow2 disk was installed with a UEFI
// bootloader (GPT header or an EFI system partition / BOOTX64.EFI / PhoenixOS
// EFI kernel). Such a disk cannot boot under SeaBIOS and must be launched with
// OVMF; detecting it prevents "This is not a bootable disk" after the installer
// ISO is ejected.
func linuxVMDiskIsEFI(vmDir, qemuImgPath string) bool {
	disk := filepath.Join(vmDir, "disk.qcow2")
	st, err := os.Stat(disk)
	if err != nil || st.Size() == 0 {
		return false
	}
	if strings.TrimSpace(qemuImgPath) == "" {
		qemuImgPath = "qemu-img"
	}
	tmp, err := os.CreateTemp("", "reims-efi-*.bin")
	if err != nil {
		return false
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)
	code, _ := apfsRun([]string{qemuImgPath, "dd", "-f", "qcow2", "-O", "raw",
		"bs=512", "count=2", "if=" + disk, "of=" + tmpPath}, 30*time.Second)
	if code == 0 {
		if raw, err := os.ReadFile(tmpPath); err == nil && len(raw) >= 1024 {
			if string(raw[512:520]) == "EFI PART" {
				return true
			}
		}
	}
	// Android-x86 / Phoenix OS EFI installs are FAT32 images whose GRUB config
	// and EFI kernel appear near the beginning of the disk.
	code, _ = apfsRun([]string{qemuImgPath, "dd", "-f", "qcow2", "-O", "raw",
		"bs=1M", "count=64", "if=" + disk, "of=" + tmpPath}, 60*time.Second)
	if code != 0 {
		return false
	}
	raw, err := os.ReadFile(tmpPath)
	if err != nil {
		return false
	}
	for _, marker := range []string{"/efi/PhoenixOS/kernel", "BOOTX64.EFI", "EFI/BOOT", "grubx64.efi"} {
		if bytes.Contains(raw, []byte(marker)) {
			return true
		}
	}
	return false
}
