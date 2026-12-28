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
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/xembed"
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
	// Family is "linux", "windows", "android" or "ios"; all are installed through
	// the same embedded-QEMU flow, so the unified VM page can offer every catalog.
	Family string `json:"family,omitempty"`
}

type LinuxVMInfo struct {
	Name         string `json:"name"`
	Image        string `json:"image"`
	ImageName    string `json:"image_name,omitempty"`
	ISO          string `json:"iso,omitempty"`
	ExtraISO     string `json:"extra_iso,omitempty"` // second CD-ROM drive (e.g. OS installer ISO inside PE)
	Installed    bool   `json:"installed"`
	CPUs         int    `json:"cpus"`
	MemoryMiB    int    `json:"memory_mib"`
	DiskGB       int    `json:"disk_gib"`
	DiskPath     string `json:"disk_path,omitempty"`
	DiskBytes    int64  `json:"disk_bytes,omitempty"`
	Directory    string `json:"directory,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	PID          int    `json:"pid,omitempty"`
	Accel        string `json:"accel,omitempty"`
	Resolution   string `json:"resolution,omitempty"`
	Displays     int    `json:"displays,omitempty"`
	NetworkMode  string `json:"network_mode,omitempty"`
	Bridge       string `json:"bridge,omitempty"`
	VNCPort      int    `json:"vnc_port,omitempty"`
	VNCWSPort    int    `json:"vnc_ws_port,omitempty"`
	NativeWindow bool   `json:"native_window,omitempty"`
	Running      bool   `json:"running"`
	// Physical-disk passthrough fields ("" for image-based VMs).
	RawDisk        string   `json:"raw_disk,omitempty"`
	RawDisks       []string `json:"raw_disks,omitempty"` // multiple passthrough devices (partitions or a whole disk)
	RawDiskName    string   `json:"raw_disk_name,omitempty"`
	RawDiskSize    string   `json:"raw_disk_size,omitempty"`
	RawDiskModel   string   `json:"raw_disk_model,omitempty"`
	Firmware       string   `json:"firmware,omitempty"`
	DiskController string   `json:"disk_controller,omitempty"` // "virtio" or "ide"; ide is required by Windows/DOS guests
	CompatProfile  string   `json:"compat_profile,omitempty"`  // "winxp" selects i440FX + legacy CPU + single core for XP-class guests
	Graphics       string   `json:"graphics,omitempty"`        // "vga" (default), "reims-vgpu", "vmware-svga", "qxl-vga", "virtio-vga" or "cirrus-vga"
	GPU            string   `json:"gpu,omitempty"`             // "auto" or a Vulkan ICD .json path for host GPU selection
	DiskCache      string   `json:"disk_cache,omitempty"`      // "default", "none", "writeback" or "unsafe" for qcow2 disk
	Audio          bool     `json:"audio,omitempty"`           // expose a PulseAudio-backed sound card (HDA / AC97 on XP)
	ExtraArgs      string   `json:"extra_args,omitempty"`      // additional raw QEMU arguments
	OSID           string   `json:"os_id,omitempty"`           // detected distro id of the guest system
	OSName         string   `json:"os_name,omitempty"`         // detected display name of the guest system
	GuestFamily    string   `json:"guest_family,omitempty"`    // "linux" or "windows"; windows guests use driver-free hardware
}

// linuxVMDriverFreeGuest reports whether a unified VM needs driver-free QEMU
// hardware (IDE disk, e1000 NIC, standard VGA, UHCI USB tablet). Windows and
// Android-x86 installation media ship neither virtio-blk nor virtio-net drivers.
func linuxVMDriverFreeGuest(name string, conf linuxVMConfig) bool {
	if linuxVMGuestFamily(name, conf) == driver.GuestFamilyWindows {
		return true
	}
	if image, ok := linuxImageByID(conf.Image); ok && image.Family == "android" {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{conf.Image, conf.OSID, conf.OSName, conf.ISO, name}, " "))
	return strings.Contains(hay, "android-x86") || strings.Contains(hay, "androidx86") ||
		strings.Contains(hay, "bliss os") || strings.Contains(hay, "phoenix")
}

// linuxVMLegacyPCGuest reports whether a guest boots best on the legacy i440FX
// (pc) machine instead of q35. XP-class guests need it for ACPI compatibility,
// and Android-x86 / Phoenix OS installers expect PIIX3 IDE, UHCI and AC97 devices.
func linuxVMLegacyPCGuest(name string, conf linuxVMConfig) bool {
	if linuxResolveCompatProfile(name, conf) == "winxp" {
		return true
	}
	if image, ok := linuxImageByID(conf.Image); ok && image.Family == "android" {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{conf.Image, conf.OSID, conf.OSName, conf.ISO, name}, " "))
	return strings.Contains(hay, "android-x86") || strings.Contains(hay, "androidx86") ||
		strings.Contains(hay, "bliss os") || strings.Contains(hay, "phoenix")
}

// linuxVMGuestFamily classifies a unified VM as "windows" or "linux". Windows
// installation media does not ship virtio drivers, so Windows guests are given
// driver-free hardware (IDE disk, e1000 NIC, standard VGA, UHCI USB tablet).
func linuxVMGuestFamily(name string, conf linuxVMConfig) string {
	if conf.Family != "" {
		return conf.Family
	}
	if linuxResolveCompatProfile(name, conf) == "winxp" {
		return driver.GuestFamilyWindows
	}
	if image, ok := linuxImageByID(conf.Image); ok {
		switch image.Family {
		case "windows":
			return driver.GuestFamilyWindows
		case "android":
			return driver.GuestFamilyAndroid
		case "ios":
			return driver.GuestFamilyIOS
		}
	}
	hay := strings.ToLower(strings.Join([]string{conf.Image, conf.OSID, conf.OSName, conf.ISO, name}, " "))
	if strings.Contains(hay, "windows") || strings.Contains(hay, "winxp") ||
		strings.Contains(hay, "win7") || strings.Contains(hay, "win10") || strings.Contains(hay, "win11") ||
		strings.Contains(hay, "firpe") {
		return driver.GuestFamilyWindows
	}
	if strings.Contains(hay, "android-x86") || strings.Contains(hay, "androidx86") ||
		strings.Contains(hay, "bliss os") || strings.Contains(hay, "phoenix") {
		return driver.GuestFamilyAndroid
	}
	if strings.Contains(hay, "ios") || strings.Contains(hay, "ipsw") || strings.Contains(hay, "iphone") || strings.Contains(hay, "ipad") {
		return driver.GuestFamilyIOS
	}
	return driver.GuestFamilyLinux
}

// linuxVMIsIOSGuest reports whether a unified VM is an iOS (virtual iPhone)
// guest. iOS firmware is Apple-signed and boots on QEMU's aarch64 virt machine
// via the extracted kernel/firmware rather than an x86 cdrom installer.
func linuxVMIsIOSGuest(name string, conf linuxVMConfig) bool {
	return linuxVMGuestFamily(name, conf) == driver.GuestFamilyIOS
}

// linuxResolveCompatProfile chooses the hardware profile used to boot a driver
// VM. Windows XP cannot parse the ACPI tables generated by q35 (ICH9/PCIe) and
// a "host" CPU, and stops with 0x000000A5 (ACPI_BIOS_ERROR). XP-class guests
// therefore need the legacy i440FX machine, a 32-bit CPU model and one core.
func linuxResolveCompatProfile(name string, conf linuxVMConfig) string {
	if strings.EqualFold(strings.TrimSpace(conf.CompatProfile), "winxp") {
		return "winxp"
	}
	lower := strings.ToLower(name)
	if (strings.Contains(lower, "winxp") || strings.Contains(lower, "windows xp") ||
		(strings.Contains(lower, "xp") && strings.Contains(lower, "win"))) &&
		strings.EqualFold(strings.TrimSpace(conf.DiskController), "ide") {
		return "winxp"
	}
	return ""
}

// linuxNormalizeGraphics maps a stored or requested graphics backend to one of
// the device models this QEMU build supports. The default is standard VGA,
// which every guest (including Windows XP) can display without extra drivers.
func linuxNormalizeGraphics(g string) string {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case "reims-vgpu", "vgpu":
		return "reims-vgpu"
	case "vmware-svga", "vmware", "svga":
		return "vmware-svga"
	case "qxl-vga", "qxl":
		return "qxl-vga"
	case "virtio-vga", "virtio":
		return "virtio-vga"
	case "cirrus-vga", "cirrus":
		return "cirrus-vga"
	default:
		return "vga"
	}
}

// linuxNormalizeDiskCache maps a disk cache setting to the values accepted by
// QEMU's -drive cache= option (empty means QEMU's default, writeback).
func linuxNormalizeDiskCache(c string) string {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case "none", "writeback", "unsafe":
		return strings.ToLower(strings.TrimSpace(c))
	default:
		return "default"
	}
}

// linuxGraphicsDevice builds the QEMU -device argument for the chosen graphics
// backend. Only VGA / QXL / virtio-vga accept xres/yres geometry properties;
// vmware-svga and cirrus-vga take no geometry arguments.
func linuxGraphicsDevice(backend string, resW, resH int) string {
	switch linuxNormalizeGraphics(backend) {
	case "reims-vgpu":
		// reims-graphics-pci needs the macOS guest kext; Linux/Android/Windows
		// guests have no driver for it and would boot to a black screen. Keep a
		// standard VGA display (built into every guest) and pass the selected
		// Vulkan ICD to the host via VK_ICD_FILENAMES at launch instead.
		return fmt.Sprintf("VGA,xres=%d,yres=%d,xmax=%d,ymax=%d", resW, resH, resW, resH)
	case "vmware-svga":
		return "vmware-svga"
	case "cirrus-vga":
		return "cirrus-vga"
	case "qxl-vga":
		return fmt.Sprintf("qxl-vga,xres=%d,yres=%d", resW, resH)
	case "virtio-vga":
		return fmt.Sprintf("virtio-vga,xres=%d,yres=%d", resW, resH)
	default:
		return fmt.Sprintf("VGA,xres=%d,yres=%d,xmax=%d,ymax=%d", resW, resH, resW, resH)
	}
}

// linuxVMPulseAvailable reports whether a reachable PulseAudio server exists
// so the audio device can be enabled without breaking VM startup.
func linuxVMPulseAvailable() bool {
	if os.Getenv("PULSE_SERVER") != "" {
		return true
	}
	uid := os.Getuid()
	candidates := []string{
		fmt.Sprintf("/run/user/%d/pulse/native", uid),
		filepath.Join(os.Getenv("HOME"), ".config/pulse"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// linuxVMConsole is written next to qemu.pid when a Linux VM starts so the UI
// can locate the display: in X11 sessions QEMU opens a native GTK window that
// xembed reparents into the app; otherwise the UI attaches via the VNC websocket.
type linuxVMConsole struct {
	VNCDisplay   int  `json:"vnc_display"`
	VNCPort      int  `json:"vnc_port"`
	WSPort       int  `json:"ws_port"`
	PID          int  `json:"pid,omitempty"`
	NativeWindow bool `json:"native_window,omitempty"`
}

type linuxVMConfig struct {
	Family string `json:"family,omitempty"`
	Image       string `json:"image"`
	ISO         string `json:"iso,omitempty"`
	ExtraISO    string `json:"extra_iso,omitempty"`
	Installed   bool   `json:"installed"`
	CPUs        int    `json:"cpus"`
	MemoryMiB   int    `json:"memory_mib"`
	DiskGB      int    `json:"disk_gib"`
	Resolution  string `json:"resolution,omitempty"`
	Displays    int    `json:"displays,omitempty"`
	NetworkMode string `json:"network_mode,omitempty"`
	Bridge      string `json:"bridge,omitempty"`
	CreatedAt   string `json:"created_at"`

	// Physical-disk passthrough (a Linux system installed on an external
	// drive): the raw block device replaces disk.qcow2, and every write goes
	// straight to the physical disk.
	RawDisk        string   `json:"raw_disk,omitempty"`        // e.g. /dev/sdc or /dev/sdc1 (device node at create time)
	RawDisks       []string `json:"raw_disks,omitempty"`       // all passthrough devices (multiple partitions / whole disk)
	RawDiskID      string   `json:"raw_disk_id,omitempty"`     // stable /dev/disk/by-id path, survives replugs
	RawDiskName    string   `json:"raw_disk_name,omitempty"`   // device base name, for display
	RawDiskSize    string   `json:"raw_disk_size,omitempty"`   // human-readable size, for display
	RawDiskModel   string   `json:"raw_disk_model,omitempty"`  // disk model, for display
	Firmware       string   `json:"firmware,omitempty"`        // "bios", "uefi" or "" (auto)
	BootHint       string   `json:"boot_hint,omitempty"`       // detected "bios"/"uefi" at create time
	DiskController string   `json:"disk_controller,omitempty"` // "virtio" (default) or "ide"; ide is required by Windows/DOS guests
	CompatProfile  string   `json:"compat_profile,omitempty"`  // "winxp" selects i440FX + legacy CPU + single core for XP-class guests
	Graphics       string   `json:"graphics,omitempty"`        // "vga" (default), "reims-vgpu", "vmware-svga", "qxl-vga", "virtio-vga" or "cirrus-vga"
	GPU            string   `json:"gpu,omitempty"`             // "auto" or a Vulkan ICD .json path for host GPU selection
	DiskCache      string   `json:"disk_cache,omitempty"`      // "default", "none", "writeback" or "unsafe" for qcow2 disk
	Audio          bool     `json:"audio,omitempty"`           // expose a PulseAudio-backed sound card (HDA / AC97 on XP)
	ExtraArgs      string   `json:"extra_args,omitempty"`      // additional raw QEMU arguments
	OSID           string   `json:"os_id,omitempty"`           // detected distro id of the guest system
	OSName         string   `json:"os_name,omitempty"`         // detected display name of the guest system
}

// linuxVMRoot returns the directory holding all unified embedded-QEMU VMs.
// iOS and Windows VMs are namespaced by guest family so their configuration,
// disks, firmware, logs and runtime files never share a path: iOS lives under
// <root>/ios/<name>, Windows under <root>/windows/<name>. Linux and Android VMs
// keep the legacy flat <root>/<name> layout so existing data is untouched.
func linuxVMRoot(cfg config.Config) string {
	return cfg.VMsRoot()
}

// linuxVMDirFor resolves the on-disk directory for a VM in the given family.
// Only iOS and Windows get a family sub-directory; Linux and Android (and the
// legacy flat layout) stay at the root so pre-existing VMs keep their paths.
func linuxVMDirFor(cfg config.Config, family, name string) string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "ios":
		return filepath.Join(linuxVMRoot(cfg), "ios", name)
	case "windows":
		return filepath.Join(linuxVMRoot(cfg), "windows", name)
	default:
		return filepath.Join(linuxVMRoot(cfg), name)
	}
}

// linuxVMDirExists reports whether a directory holds a unified VM config marker.
func linuxVMDirExists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "linux-vm.json"))
	return err == nil
}

// findLinuxVMDir locates a VM directory by name, searching the legacy flat
// layout first, then the iOS and Windows family sub-directories. VM names are
// unique across all families, so the first match is unambiguous.
func findLinuxVMDir(cfg config.Config, name string) string {
	name = strings.TrimSpace(name)
	if !windowsVMNameRe.MatchString(name) {
		return ""
	}
	root := linuxVMRoot(cfg)
	candidates := []string{
		filepath.Join(root, name),
		filepath.Join(root, "ios", name),
		filepath.Join(root, "windows", name),
	}
	// VMs may live in a custom directory or have been migrated; the reims-ctl
	// registry tracks their absolute paths across the whole system.
	if registered, err := reims.ListRegisteredVMs(cfg.DataRoot); err == nil {
		for _, vm := range registered {
			if strings.EqualFold(vm.Name, name) && vm.Directory != "" {
				candidates = append(candidates, vm.Directory)
			}
		}
	}
	for _, c := range candidates {
		if linuxVMDirExists(c) {
			return c
		}
	}
	return ""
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
			Family:   "linux",
		},
		{
			ID:       "ubuntu-24.04.3-live-server-amd64",
			Name:     "Ubuntu 24.04.3 Server",
			Version:  "24.04.3 LTS",
			Arch:     "x86_64",
			Filename: "ubuntu-24.04.3-live-server-amd64.iso",
			Size:     "3.1 GiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/ubuntu-releases/24.04.3/ubuntu-24.04.3-live-server-amd64.iso",
			Family:   "linux",
		},
		{
			ID:       "debian-13.8.0-netinst-amd64",
			Name:     "Debian 13.8 netinst",
			Version:  "13.8",
			Arch:     "x86_64",
			Filename: "debian-13.8.0-amd64-netinst.iso",
			Size:     "758 MiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/debian-cd/13.8.0/amd64/iso-cd/debian-13.8.0-amd64-netinst.iso",
			Family:   "linux",
		},
		{
			ID:       "alpine-3.25.1-standard-x86_64",
			Name:     "Alpine Linux 3.25.1",
			Version:  "3.25.1",
			Arch:     "x86_64",
			Filename: "alpine-standard-3.25.1-x86_64.iso",
			Size:     "378 MiB",
			URL:      "https://mirrors.tuna.tsinghua.edu.cn/alpine/v3.25/releases/x86_64/alpine-standard-3.25.1-x86_64.iso",
			Family:   "linux",
		},
	}
}

// builtinAndroidImages returns the curated x86 Android ISOs (Android-x86 and
// Phoenix OS). These kernels ship IDE, e1000 and standard VGA drivers but no
// virtio drivers, so Android VMs are booted with the driver-free hardware
// profile (see linuxVMDriverFreeGuest).
func builtinAndroidImages() []LinuxVMImage {
	return []LinuxVMImage{
		{
			ID:       "phoenix-os-3.6.1-x64",
			Name:     "凤凰系统 3.6.1 (Android 7.1 64 位)",
			Version:  "3.6.1.564",
			Arch:     "x86_64",
			Filename: "PhoenixOSInstaller_v3.6.1.564_x64.iso",
			Size:     "850 MiB",
			URL:      "https://archive.org/download/phoenixosinstallerv3.6.1-x64/PhoenixOSInstaller_v3.6.1.564_x64.iso",
			Family:   "android",
		},
		{
			ID:       "android-x86-9.0-r2-x64",
			Name:     "Android-x86 9.0 r2 (64 位)",
			Version:  "9.0 r2",
			Arch:     "x86_64",
			Filename: "android-x86_64-9.0-r2.iso",
			Size:     "921 MiB",
			URL:      "https://downloads.sourceforge.net/project/android-x86/Release%209.0/android-x86_64-9.0-r2.iso",
			Family:   "android",
		},
		{
			ID:       "android-x86-9.0-r2-x86",
			Name:     "Android-x86 9.0 r2 (32 位)",
			Version:  "9.0 r2",
			Arch:     "x86",
			Filename: "android-x86-9.0-r2.iso",
			Size:     "726 MiB",
			URL:      "https://downloads.sourceforge.net/project/android-x86/Release%209.0/android-x86-9.0-r2.iso",
			Family:   "android",
		},
	}
}

// builtinIOSImages returns curated iOS IPSW restore images for the virtual
// iPhone (VPhone) feature. iOS firmware is Apple-signed; the image is extracted
// from the official IPSW and booted on QEMU's aarch64 virt machine. The catalog
// entries carry the Apple CDN URL so the app can download the pinned restore
// image; the actual boot uses the extracted kernel/firmware, not the ISO as a
// cdrom. iOS guests need the aarch64 virt machine (see linuxVMIsIOSGuest).
func builtinIOSImages() []LinuxVMImage {
	return []LinuxVMImage{
		{
			ID:       "ios-iphone16-18.5-restore",
			Name:     "iPhone 16 (iOS 18.5)",
			Version:  "18.5",
			Arch:     "aarch64",
			Filename: "iPhone16,1_18.5_Restore.ipsw",
			Size:     "待确认",
			URL:      "https://updates.cdn-apple.com/2025FallFCS/c202a724-db7e-4d56-917b-110aa0226507/iPhone16,1_18.5_Restore.ipsw",
			Family:   "ios",
		},
		{
			ID:       "ios-ipad16-18.5-restore",
			Name:     "iPad 16 (iPadOS 18.5)",
			Version:  "18.5",
			Arch:     "aarch64",
			Filename: "iPad16,1_18.5_Restore.ipsw",
			Size:     "待确认",
			URL:      "https://updates.cdn-apple.com/2025FallFCS/c202a724-db7e-4d56-917b-110aa0226507/iPad16,1_18.5_Restore.ipsw",
			Family:   "ios",
		},
	}
}

// builtinUnifiedImages returns the full built-in catalog shared by the single
// VM page: Linux distro ISOs, the built-in Windows ISO, Android-x86 ISOs and
// iOS IPSW restore images. All families boot through the same embedded-QEMU
// (startLinuxVM) pipeline.
func builtinUnifiedImages() []LinuxVMImage {
	images := builtinLinuxImages()
	for _, win := range builtinWindowsImages {
		images = append(images, LinuxVMImage{
			ID:       win.ID,
			Name:     win.Name,
			Version:  win.Version,
			Arch:     win.Arch,
			Filename: win.Filename,
			Size:     win.Size,
			URL:      win.URL,
			Family:   "windows",
		})
	}
	images = append(images, builtinAndroidImages()...)
	return append(images, builtinIOSImages()...)
}

func linuxImageByID(id string) (LinuxVMImage, bool) {
	for _, image := range builtinUnifiedImages() {
		if image.ID == id {
			return image, true
		}
	}
	return LinuxVMImage{}, false
}

// linuxISODir keeps each family's ISOs in its own cache directory so ISOs
// downloaded by earlier builds (downloads/windows) are reused.
func linuxISODir(cfg config.Config, image LinuxVMImage) string {
	family := image.Family
	switch family {
	case "windows", "android", "ios":
	default:
		family = "linux"
	}
	return filepath.Join(cfg.DataRoot, "downloads", family)
}

func linuxISOPath(cfg config.Config, image LinuxVMImage) string {
	return filepath.Join(linuxISODir(cfg, image), image.Filename)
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
	case strings.Contains(image.URL, "downloads.sourceforge.net/project/android-x86/"):
		// The project's /files/.../download endpoint picks another SourceForge
		// mirror when downloads.sourceforge.net is throttled or unreachable.
		urls = append(urls, "https://sourceforge.net/projects/android-x86/files/Release%209.0/"+image.Filename+"/download")
	case strings.Contains(image.URL, "archive.org/download/"):
		// Internet Archive serves the same item from its distributed nodes;
		// try them in turn when the main download host is throttled.
		item := strings.TrimPrefix(image.URL, "https://archive.org/download/")
		urls = append(urls,
			"https://ia800603.us.archive.org/21/items/"+item,
			"https://ia600603.us.archive.org/21/items/"+item,
		)
	}
	return urls
}

// ListLinuxVMImages returns the built-in distro catalog annotated with whether
// each ISO is already cached under <data>/downloads/linux.
func (a *App) ListLinuxVMImages() []LinuxVMImage {
	cfg := a.runtimeConfig()
	images := builtinUnifiedImages()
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
	dir := linuxISODir(cfg, image)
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

// SaveLinuxVMImageAs saves a cached built-in image (Linux or Windows) to a
// user-chosen local path. An empty destination means the save dialog was
// cancelled and is a no-op.
func (a *App) SaveLinuxVMImageAs(id, dest string) (string, error) {
	image, ok := linuxImageByID(strings.TrimSpace(id))
	if !ok {
		return "", fmt.Errorf("未知的镜像: %s", id)
	}
	src := linuxISOPath(a.runtimeConfig(), image)
	if info, err := os.Stat(src); err != nil || info.Size() == 0 {
		return "", fmt.Errorf("镜像尚未下载: %s", image.Name)
	}
	target := strings.TrimSpace(dest)
	if target == "" {
		return "", nil
	}
	return a.saveImageAsTask(src, target)
}

// saveImageAsTask tracks a save-as copy as a task so the UI shows a live
// progress bar and percentage while large images are written to disk.
func (a *App) saveImageAsTask(src, dest string) (string, error) {
	taskID := a.tasks.mgr.start("image-save", filepath.Base(dest), "", nil)
	err := saveImageFileWithProgress(src, dest, func(done, total int64) {
		percent := -1.0
		if total > 0 {
			percent = float64(done) * 100 / float64(total)
		}
		a.tasks.mgr.update(taskID, host.Update{Kind: host.KindProgress, Done: done, Total: total, Percent: percent})
	})
	a.tasks.mgr.finish(taskID, dest, err)
	if err != nil {
		return "", err
	}
	return dest, nil
}

// saveImageFile stores src at dest. On the same filesystem it tries a hard link
// first (instant, no extra disk usage); otherwise it streams a copy into a
// temporary sibling file and atomically renames it into place, so an existing
// destination is never left half-written on failure.
func saveImageFile(src, dest string) error {
	return saveImageFileWithProgress(src, dest, nil)
}

// progressWriter wraps an io.Writer and reports cumulative bytes at a capped
// cadence so copying a multi-gigabyte image does not flood the event stream.
type progressWriter struct {
	w      io.Writer
	done   int64
	total  int64
	last   time.Time
	report func(done, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if p.report != nil && (p.done >= p.total || time.Since(p.last) >= 100*time.Millisecond) {
		p.last = time.Now()
		p.report(p.done, p.total)
	}
	return n, err
}

func saveImageFileWithProgress(src, dest string, onProgress func(done, total int64)) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	if srcInfo.IsDir() {
		return fmt.Errorf("源文件不是镜像文件: %s", src)
	}
	report := func(done int64) {
		if onProgress != nil {
			onProgress(done, srcInfo.Size())
		}
	}
	target := filepath.Clean(dest)
	if dstInfo, err := os.Stat(target); err == nil {
		if dstInfo.IsDir() {
			return fmt.Errorf("目标路径是目录: %s", target)
		}
		if os.SameFile(srcInfo, dstInfo) {
			report(srcInfo.Size())
			return nil
		}
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, statErr := os.Stat(target); os.IsNotExist(statErr) {
		if err := os.Link(src, target); err == nil {
			report(srcInfo.Size())
			return nil
		}
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(dir, ".reims-save-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	buf := make([]byte, 4<<20)
	writer := &progressWriter{w: tmp, total: srcInfo.Size(), report: onProgress}
	if _, err := io.CopyBuffer(writer, in, buf); err != nil {
		return err
	}
	report(srcInfo.Size())
	if err := tmp.Chmod(0o644); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		// On platforms where rename cannot replace an existing file, remove the
		// old destination only after the staged copy has completed successfully.
		if _, statErr := os.Stat(target); statErr == nil {
			if rmErr := os.Remove(target); rmErr == nil {
				return os.Rename(tmpName, target)
			}
		}
		return err
	}
	return nil
}

// linuxMigrateLegacyWindowsVMs converts VMs created by the retired Windows
// page (windows-vm.json) into the unified embedded-QEMU format (linux-vm.json)
// in place, preserving disk.qcow2 and OVMF files. The old descriptor is kept
// as windows-vm.json.bak for rollback.
func linuxMigrateLegacyWindowsVMs(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !windowsVMNameRe.MatchString(entry.Name()) {
			continue
		}
		vmDir := filepath.Join(root, entry.Name())
		legacy := filepath.Join(vmDir, "windows-vm.json")
		unified := filepath.Join(vmDir, "linux-vm.json")
		if _, err := os.Stat(unified); err == nil {
			continue
		}
		data, err := os.ReadFile(legacy)
		if err != nil {
			continue
		}
		var old windowsVMConfig
		if json.Unmarshal(data, &old) != nil {
			continue
		}
		conf := linuxVMConfig{
			Image:          old.Image,
			Installed:      old.Installed,
			CPUs:           old.CPUs,
			MemoryMiB:      old.MemoryMiB,
			DiskGB:         old.DiskGB,
			Resolution:     linuxDefaultResolution,
			Displays:       1,
			NetworkMode:    "nat",
			Firmware:       "uefi",
			DiskController: "ide",
			Audio:          true,
			CreatedAt:      old.CreatedAt,
		}
		if out, err := json.MarshalIndent(conf, "", "  "); err == nil {
			_ = os.WriteFile(unified, out, 0o644)
			_ = os.Rename(legacy, legacy+".bak")
		}
	}
}

// ListLinuxVMs returns every created VM (Linux and migrated Windows guests)
// with its running state. VMs are discovered from the legacy flat root layout
// as well as the iOS and Windows family sub-directories, so both pre-existing
// VMs and the newly namespaced ones are listed together.
func (a *App) ListLinuxVMs() []LinuxVMInfo {
	cfg := a.runtimeConfig()
	root := linuxVMRoot(cfg)
	linuxMigrateLegacyWindowsVMs(root)
	out := make([]LinuxVMInfo, 0)
	accel := "TCG"
	if host.ProbeKVM() == host.KVMReady {
		accel = "KVM"
	}

	// Collect every VM directory: legacy flat layout plus ios/ windows/ sub-trees.
	var vmDirs []string
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			if entry.Name() == "ios" || entry.Name() == "windows" {
				// Family namespace: scan its VM children.
				sub, subErr := os.ReadDir(filepath.Join(root, entry.Name()))
				if subErr != nil {
					continue
				}
				for _, subEntry := range sub {
					if subEntry.IsDir() && windowsVMNameRe.MatchString(subEntry.Name()) {
						vmDirs = append(vmDirs, filepath.Join(root, entry.Name(), subEntry.Name()))
					}
				}
				continue
			}
			if windowsVMNameRe.MatchString(entry.Name()) {
				vmDirs = append(vmDirs, filepath.Join(root, entry.Name()))
			}
		}
	}

	// Include VMs whose directory lives outside the root (custom VMsDir or a
	// migrated VM), discovered from the reims-ctl registry by absolute path.
	seenDirs := make(map[string]bool, len(vmDirs))
	for _, d := range vmDirs {
		seenDirs[filepath.Clean(d)] = true
	}
	if registered, err := reims.ListRegisteredVMs(cfg.DataRoot); err == nil {
		for _, vm := range registered {
			dir := filepath.Clean(vm.Directory)
			if dir == "" || seenDirs[dir] || !linuxVMDirExists(dir) {
				continue
			}
			seenDirs[dir] = true
			vmDirs = append(vmDirs, dir)
		}
	}

	for _, vmDir := range vmDirs {
		name := filepath.Base(vmDir)
		data, err := os.ReadFile(filepath.Join(vmDir, "linux-vm.json"))
		if err != nil {
			continue
		}
		var conf linuxVMConfig
		if json.Unmarshal(data, &conf) != nil {
			continue
		}
		a.ensureLinuxVMListed(cfg, vmDir, name, conf)
		resolution := strings.TrimSpace(conf.Resolution)
		if resolution == "" {
			resolution = linuxDefaultResolution
		}
		displays := conf.Displays
		if displays < 1 || displays > 4 {
			displays = 1
		}
		info := LinuxVMInfo{
			Name: name, Image: conf.Image, ImageName: linuxVMImageName(conf),
			ISO: conf.ISO, ExtraISO: conf.ExtraISO, Installed: conf.Installed,
			CPUs: conf.CPUs, MemoryMiB: conf.MemoryMiB, DiskGB: conf.DiskGB,
			DiskPath:  filepath.Join(vmDir, "disk.qcow2"),
			Directory: vmDir, CreatedAt: conf.CreatedAt, Accel: accel,
			Resolution: resolution, Displays: displays,
			NetworkMode: normalizeLinuxNetworkMode(conf.NetworkMode), Bridge: conf.Bridge,
			RawDisk: conf.RawDisk, RawDisks: conf.RawDisks, RawDiskName: conf.RawDiskName,
			RawDiskSize: conf.RawDiskSize, RawDiskModel: conf.RawDiskModel,
			Firmware: conf.Firmware, DiskController: conf.DiskController,
			CompatProfile: linuxResolveCompatProfile(name, conf),
			Graphics:      linuxNormalizeGraphics(conf.Graphics),
			GPU:           conf.GPU,
			DiskCache:     linuxNormalizeDiskCache(conf.DiskCache),
			Audio:         conf.Audio, ExtraArgs: conf.ExtraArgs,
			GuestFamily: linuxVMGuestFamily(name, conf),
		}
		if conf.RawDisk != "" || conf.RawDiskID != "" {
			device := conf.RawDisk
			if conf.RawDiskID != "" {
				if resolved, err := linuxRawResolveID(conf.RawDiskID); err == nil {
					device = resolved
				}
			}
			if osInfo := linuxOSProbeCached(device); osInfo.ID != "" {
				info.OSID, info.OSName = osInfo.ID, osInfo.Name
			} else if conf.OSID != "" {
				info.OSID, info.OSName = conf.OSID, conf.OSName
			}
		} else if osInfo := linuxOSFromImageID(conf.Image, conf.ISO); osInfo.ID != "" {
			info.OSID = osInfo.ID
			info.OSName = info.ImageName
		}
		if conf.RawDisk != "" {
			info.DiskPath = ""
			info.DiskGB = 0
		}
		if st, err := os.Stat(info.DiskPath); err == nil {
			info.DiskBytes = st.Size()
		}
		if pid := a.linuxVMPID(vmDir); pid > 0 {
			info.PID = pid
			info.Running = true
			if raw, err := os.ReadFile(filepath.Join(vmDir, "console.json")); err == nil {
				var console linuxVMConsole
				if json.Unmarshal(raw, &console) == nil {
					info.NativeWindow = console.NativeWindow
					if console.WSPort > 0 {
						info.VNCPort = console.VNCPort
						info.VNCWSPort = console.WSPort
					}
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
	root := findLinuxVMDir(cfg, name)
	if root == "" {
		return driver.VMInfo{}, false
	}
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
	return a.createLinuxVM(name, imageID, isoPath, cpus, memoryMiB, diskGB, "")
}

// CreateLinuxVMForFamily is the family-aware creation entry used by the
// per-system pages. The UI knows which system page the user is on, so passing
// family explicitly prevents a local ISO on the Windows or iOS page from being
// misclassified from its filename and landing in the wrong namespace / list.
func (a *App) CreateLinuxVMForFamily(name, imageID, isoPath, family string, cpus, memoryMiB, diskGB int) error {
	return a.createLinuxVM(name, imageID, isoPath, cpus, memoryMiB, diskGB, family)
}

func (a *App) createLinuxVM(name, imageID, isoPath string, cpus, memoryMiB, diskGB int, requestedFamily string) error {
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
			return fmt.Errorf("找不到本地镜像文件: %s", abs)
		}
		if st.IsDir() || st.Size() <= 0 {
			return fmt.Errorf("本地镜像无效: %s", abs)
		}
		lower := strings.ToLower(abs)
		if strings.HasSuffix(lower, ".ipsw") {
			iso = abs
			imageID = linuxLocalImageID
		} else if strings.HasSuffix(lower, ".iso") {
			iso = abs
			imageID = linuxLocalImageID
		} else {
			return fmt.Errorf("请选择 .iso 或 .ipsw 镜像文件: %s", abs)
		}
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
	// Determine the guest family. An explicit family from the per-system page
	// wins for local media so a local ISO on the Windows or iOS page is never
	// misclassified by its filename and lands in the wrong namespace / list.
	// Built-in catalog images carry an authoritative family; reject a mismatch
	// with the requested system page so iOS and Windows never borrow each
	// other's images, config or disk.
	requestedFamily = strings.ToLower(strings.TrimSpace(requestedFamily))
	if requestedFamily != driver.GuestFamilyIOS && requestedFamily != driver.GuestFamilyWindows && requestedFamily != driver.GuestFamilyLinux {
		requestedFamily = ""
	}
	family := ""
	if image, ok := linuxImageByID(imageID); ok {
		family = image.Family
		// The Linux page also hosts Android-x86 guests.
		compatible := family == requestedFamily ||
			(requestedFamily == driver.GuestFamilyLinux && family == driver.GuestFamilyAndroid)
		if requestedFamily != "" && !compatible {
			return fmt.Errorf("镜像 %s 属于 %s 系统，不能在当前页面创建", image.Name, family)
		}
	} else if requestedFamily != "" {
		if requestedFamily == driver.GuestFamilyIOS && !strings.HasSuffix(strings.ToLower(iso), ".ipsw") {
			return fmt.Errorf("iOS 虚拟机请使用 .ipsw 固件镜像")
		}
		if requestedFamily != driver.GuestFamilyIOS && strings.HasSuffix(strings.ToLower(iso), ".ipsw") {
			return fmt.Errorf(".ipsw 固件仅用于 iOS 虚拟机")
		}
		family = requestedFamily
	} else if strings.HasSuffix(strings.ToLower(iso), ".ipsw") {
		family = driver.GuestFamilyIOS
	} else if strings.HasSuffix(strings.ToLower(iso), ".iso") {
		family = linuxVMGuestFamily(name, linuxVMConfig{Image: imageID, ISO: iso})
		if family != driver.GuestFamilyIOS && family != driver.GuestFamilyWindows {
			family = driver.GuestFamilyLinux
		}
	}
	// VM names are globally unique across all families so that name-based
	// lookups (start/stop/delete/frames) stay unambiguous.
	if findLinuxVMDir(cfg, name) != "" {
		return fmt.Errorf("虚拟机已存在: %s", name)
	}
	vmDir := linuxVMDirFor(cfg, family, name)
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
		Family: family, Image: imageID, ISO: iso, CPUs: cpus, MemoryMiB: memoryMiB, DiskGB: diskGB,
		Resolution: linuxDefaultResolution, Displays: 1, NetworkMode: "nat",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if imageID != linuxLocalImageID {
		conf.ISO = ""
	}
	// Windows and Android-x86 images have no virtio-blk/virtio-net driver out
	// of the box, so default them to the IDE controller. Windows uses UEFI for
	// Secure Boot / modern installers; Android-x86 boots via legacy BIOS.
	// iOS boots on the aarch64 virt machine, which uses virtio peripherals
	// natively; no driver-free IDE/e1000 stack is needed.
	if image, ok := linuxImageByID(imageID); ok {
		switch image.Family {
		case "windows":
			conf.DiskController = "ide"
			conf.Firmware = "uefi"
			conf.Audio = true
		case "android":
			conf.DiskController = "ide"
			conf.Audio = true
		case "ios":
			conf.DiskController = "virtio"
		}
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

// linuxVMDiskHasBootPartition reports whether a VM's system disk has a valid
// MBR partition table with at least one partition or a GPT header. Installers
// sometimes write a boot sector + filesystem data before finishing the
// partition table; ejecting the installer in that state leaves a disk that
// fails with "This is not a bootable disk" on the next boot.
func linuxVMDiskHasBootPartition(vmDir, qemuImgPath string) (bool, error) {
	disk := filepath.Join(vmDir, "disk.qcow2")
	st, err := os.Stat(disk)
	if err != nil || st.Size() == 0 {
		return false, nil
	}
	if strings.TrimSpace(qemuImgPath) == "" {
		qemuImgPath = "qemu-img"
	}
	tmp, err := os.CreateTemp("", "reims-mbr-*.bin")
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)
	code, _ := apfsRun([]string{qemuImgPath, "dd", "-f", "qcow2", "-O", "raw",
		"bs=512", "count=2", "if=" + disk, "of=" + tmpPath}, 30*time.Second)
	if code != 0 {
		return false, nil
	}
	raw, err := os.ReadFile(tmpPath)
	if err != nil || len(raw) < 512 {
		return false, nil
	}
	// GPT header at LBA 1.
	if len(raw) >= 1024 && string(raw[512:520]) == "EFI PART" {
		return true, nil
	}
	mbr := raw[:512]
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return false, nil
	}
	// Four 16-byte MBR partition entries starting at 0x1BE: a non-zero
	// partition type (byte 4) with a non-zero start LBA marks a real partition.
	for off := 0x1BE; off < 0x1FE; off += 16 {
		entry := mbr[off : off+16]
		if entry[4] != 0 && (entry[8] != 0 || entry[9] != 0 || entry[10] != 0 || entry[11] != 0) {
			return true, nil
		}
	}
	return false, nil
}

// EjectLinuxISO marks the VM as installed so later boots no longer attach the
// install ISO and boot from the system disk instead. It refuses to do so when
// the system disk has no boot partition yet, preventing a half-finished
// installation from being mistaken for a completed one.
func (a *App) EjectLinuxISO(name string) error {
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	_, qemuImgPath := linuxQEMUPaths(a)
	if ok, err := linuxVMDiskHasBootPartition(vmDir, qemuImgPath); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("系统盘尚未完成分区/引导写入，不能弹出安装镜像；请先在虚拟机内完成系统安装，看到能从硬盘启动后再弹出")
	}
	conf.Installed = true
	data, _ := json.MarshalIndent(conf, "", "  ")
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		return err
	}
	a.afterLinuxVMChange()
	return nil
}

// SetLinuxExtraISO attaches or ejects a second CD-ROM ISO on a unified VM.
// Booting from a PE ISO in the primary drive while keeping an OS installer ISO
// in the second drive lets the user install a system from inside PE. An empty
// isoPath ejects the second ISO. The change takes effect on the next VM start.
func (a *App) SetLinuxExtraISO(name, isoPath string) error {
	vmDir, conf, err := a.loadLinuxVM(name)
	if err != nil {
		return err
	}
	extra := strings.TrimSpace(isoPath)
	if extra != "" {
		if linuxVMIsIOSGuest(name, conf) {
			return fmt.Errorf("iOS 虚拟机不支持挂载第二个 ISO 镜像")
		}
		abs, err := filepath.Abs(extra)
		if err != nil {
			return err
		}
		if !strings.HasSuffix(strings.ToLower(abs), ".iso") {
			return fmt.Errorf("第二镜像请选择 .iso 文件: %s", abs)
		}
		if st, err := os.Stat(abs); err != nil || st.IsDir() || st.Size() == 0 {
			return fmt.Errorf("找不到第二镜像文件: %s", abs)
		}
		extra = abs
	}
	conf.ExtraISO = extra
	data, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), data, 0o644); err != nil {
		return err
	}
	a.afterLinuxVMChange()
	return nil
}

// linuxVMExtraCDArgs builds the QEMU arguments for the optional second CD-ROM
// drive (ExtraISO), keeping an OS installer ISO visible inside a PE environment
// booted from cd0. All existing disk/cd0 devices default to IDE unit 0, so
// ide.1:1 is free on both i440FX/PIIX3 and q35/ICH9. iOS guests run on aarch64
// virt (no IDE bus) and are excluded.
func linuxVMExtraCDArgs(name string, conf linuxVMConfig) []string {
	extraISO := strings.TrimSpace(conf.ExtraISO)
	if extraISO == "" || linuxVMIsIOSGuest(name, conf) {
		return nil
	}
	if st, err := os.Stat(extraISO); err != nil || st.IsDir() || st.Size() == 0 {
		return nil
	}
	return []string{
		"-drive", "id=cd1,if=none,format=raw,readonly=on,media=cdrom,file=" + extraISO,
		"-device", "ide-cd,bus=ide.1,unit=1,drive=cd1",
	}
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
	vmDir := findLinuxVMDir(cfg, strings.TrimSpace(name))
	if vmDir == "" {
		return "", conf, fmt.Errorf("不是 Linux 虚拟机: %s", name)
	}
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

// linuxIOSQEMUPath resolves the aarch64 QEMU binary used to boot iOS guests.
// iOS firmware is Apple-signed and runs on QEMU's aarch64 virt machine. On an
// x86 host there is no aarch64 KVM, so the emulator falls back to TCG (slow but
// functional); on an aarch64 host with KVM it can accelerate. The binary is
// looked up first in the user-local aarch64-qemu tree (downloaded on demand),
// then the system installation.
func linuxIOSQEMUPath(a *App) string {
	candidates := []string{}
	if a != nil {
		if base := os.Getenv("REIMS_AARCH64_QEMU_DIR"); base != "" {
			candidates = append(candidates, filepath.Join(base, "qemu-system-aarch64"))
		}
	}
	home, _ := os.UserHomeDir()
	candidates = append(candidates,
		filepath.Join(home, ".local", "aarch64-qemu", "sysroot", "usr", "bin", "qemu-system-aarch64"),
	)
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("qemu-system-aarch64"); err == nil {
		return p
	}
	return ""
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
	qemuPath, qemuImgPath := linuxQEMUPaths(a)
	if qemuPath == "" {
		return fmt.Errorf("找不到 qemu-system-x86_64")
	}
	// Auto-detect EFI/GPT-installed disks (e.g. Phoenix OS UEFI installs) when
	// no firmware was explicitly set, so booting from the system disk after
	// ejecting the installer does not fail with "This is not a bootable disk".
	if strings.TrimSpace(conf.Firmware) == "" && linuxVMDiskIsEFI(vmDir, qemuImgPath) {
		conf.Firmware = "uefi"
		if out, err := json.MarshalIndent(conf, "", "  "); err == nil {
			_ = os.WriteFile(filepath.Join(vmDir, "linux-vm.json"), out, 0o644)
		}
		a.emitLog("linux-vm", "Auto-detected EFI disk for "+filepath.Base(vmDir)+", enabling UEFI (OVMF)")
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

	// Prefer a native QEMU display window reparented into the app via xembed;
	// no noVNC relay in an X11 session. Keep the VNC websocket as a fallback for
	// headless / non-X11 sessions and for QMP-independent screenshot needs.
	nativeWindow := xembed.Available()
	vncDisplay, vncWSPort, err := allocateLinuxVNC()
	if err != nil {
		return err
	}
	vncPort := 5900 + vncDisplay

	var args []string
	displayArg := "none"
	if nativeWindow {
		displayArg = "gtk"
	}

	// iOS (virtual iPhone) guests boot on QEMU's aarch64 virt machine from the
	// kernel/firmware extracted from an Apple-signed IPSW. This is a completely
	// different machine class than the x86 q35/pc guests, so it takes a separate
	// argument path and jumps straight to the shared QEMU launch block.
	iosGuest := linuxVMIsIOSGuest(name, conf)
	if iosGuest {
		iosQemu := linuxIOSQEMUPath(a)
		if iosQemu == "" {
			return fmt.Errorf("找不到 qemu-system-aarch64，无法启动 iOS 虚拟机；请先准备 aarch64 QEMU 运行时")
		}
		qemuPath = iosQemu
		// On an x86 host there is no aarch64 KVM, so iOS boots under TCG
		// (functional but slow). On an aarch64 host with KVM, QEMU can use it
		// transparently via the virt machine's default accelerator.
		iosKernel, iosInitrd, iosErr := linuxIOSExtractFirmware(vmDir, a.runtimeConfig(), conf)
		if iosErr != nil {
			return iosErr
		}
		iosArgs := []string{
			"-name", name,
			"-machine", "virt,accel=tcg",
			"-cpu", "max",
			"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", conf.CPUs, conf.CPUs),
			"-m", fmt.Sprintf("%dM", conf.MemoryMiB),
			"-kernel", iosKernel,
			"-initrd", iosInitrd,
			"-append", "console=ttyAMA0",
		}
		// The virt machine exposes virtio peripherals natively; iOS firmware
		// carries virtio-blk / virtio-net / virtio-gpu drivers, so attach them
		// directly rather than the x86 IDE/e1000 driver-free stack.
		iosArgs = append(iosArgs,
			"-drive", "id=disk,if=none,format=qcow2,file="+filepath.Join(vmDir, "disk.qcow2"),
			"-device", "virtio-blk-device,drive=disk,bootindex=1",
		)
		switch normalizeLinuxNetworkMode(conf.NetworkMode) {
		case "off":
		case "bridge":
			bridge := strings.TrimSpace(conf.Bridge)
			if bridge == "" {
				return fmt.Errorf("桥接网络未选择宿主机网桥")
			}
			if err := ensureLinuxBridgeHelper(bridge); err != nil {
				return err
			}
			iosArgs = append(iosArgs,
				"-netdev", "bridge,id=net0,br="+bridge+",helper="+linuxSystemBridgeHelper,
				"-device", "virtio-net-device,netdev=net0",
			)
		default:
			iosArgs = append(iosArgs,
				"-netdev", "user,id=net0,ipv6=off",
				"-device", "virtio-net-device,netdev=net0",
			)
		}
		resW, resH := parseLinuxResolution(conf.Resolution)
		for i := 0; i < max(1, conf.Displays); i++ {
			iosArgs = append(iosArgs, "-device", fmt.Sprintf("virtio-gpu-device,xres=%d,yres=%d", resW, resH))
		}
		iosArgs = append(iosArgs,
			"-k", "en-us",
			"-display", map[bool]string{true: "gtk", false: "none"}[nativeWindow],
			"-vnc", fmt.Sprintf("127.0.0.1:%d,websocket=%d,share=force-shared", vncDisplay, vncWSPort),
			"-serial", "file:"+filepath.Join(vmDir, "logs", "serial.log"),
			"-msg", "timestamp=on",
			"-monitor", "none",
			"-qmp", "unix:"+qmpSock+",server=on,wait=off",
			"-pidfile", pidFile,
		)
		args = iosArgs
	}

	// Windows XP's ACPI parser rejects q35's ICH9/PCIe tables and modern host
	// CPU features with STOP 0x000000A5 (ACPI_BIOS_ERROR). Fall back to the
	// legacy i440FX machine, a 32-bit CPU model and a single core for XP.
	xpMode := linuxResolveCompatProfile(name, conf) == "winxp"

	if !iosGuest {
		accel := "tcg"
		cpuArg := "max"
		if host.ProbeKVM() == host.KVMReady {
			accel = "kvm"
			cpuArg = "host"
		}
		// Windows and Android-x86 media carry no virtio drivers. Expose driver-free
		// hardware to those guests so networking, graphics and USB work immediately
		// after install without loading a virtio ISO.
		driverFree := linuxVMDriverFreeGuest(name, conf)
		legacyPC := linuxVMLegacyPCGuest(name, conf)
		machineArg := "q35,accel=" + accel
		smpCPUs := conf.CPUs
		if legacyPC {
			machineArg = "pc,accel=" + accel
		}
		if xpMode {
			cpuArg = "qemu32"
			smpCPUs = 1
		}
		// Physical-disk passthrough: prepare the raw device (safety checks,
		// unmount, write access) and choose the firmware before building args.
		var firmwareArgs []string
		var diskArgs []string
		rawDisks := linuxRawDisksOf(conf)
		if len(rawDisks) > 0 {
			// Resolve the first device through the stable by-id identity first:
			// device letters (sdb, sdc, …) shift when USB drives are replugged,
			// and a stale node would point QEMU at the wrong physical disk.
			if id := strings.TrimSpace(conf.RawDiskID); id != "" {
				if resolved, resolveErr := linuxRawResolveID(id); resolveErr == nil {
					rawDisks[0] = resolved
				} else if _, statErr := os.Stat(rawDisks[0]); statErr != nil {
					return resolveErr
				}
			}
			for _, raw := range rawDisks {
				if !partitionDeviceRe.MatchString(raw) {
					return fmt.Errorf("设备路径不合法: %s", raw)
				}
				if st, err := os.Stat(raw); err != nil || st.IsDir() {
					return fmt.Errorf("找不到物理设备 %s，请确认移动硬盘已连接", raw)
				}
				if used := a.linuxRawDiskInHostUse(raw); used != "" {
					return fmt.Errorf("该设备承载宿主机系统的 %s，不能直通", used)
				}
				if err := linuxRawUnmountDisk(raw); err != nil {
					return err
				}
				if err := linuxRawGrantDevice(raw); err != nil {
					return err
				}
			}
			fw := strings.ToLower(strings.TrimSpace(conf.Firmware))
			if fw == "" {
				hint := linuxRawDetectBootHint(rawDisks[0])
				if hint == "uefi" {
					fw = "uefi"
				} else {
					fw = "bios"
				}
			}
			if fw == "uefi" {
				codePath, varsPath, err := windowsInstallFirmware(vmDir, true)
				if err != nil {
					return err
				}
				firmwareArgs = append(firmwareArgs,
					"-drive", "if=pflash,format=raw,readonly=on,file="+codePath,
					"-drive", "if=pflash,format=raw,file="+varsPath,
				)
			}
			// Each passthrough device becomes one disk. The first is the boot
			// device (usually the EFI System Partition); the rest are data/root
			// partitions the guest mounts by filesystem UUID. Windows/DOS guests
			// need IDE; Linux uses virtio.
			ctrl := strings.ToLower(strings.TrimSpace(conf.DiskController))
			if ctrl == "ide" || driverFree {
				for i, raw := range rawDisks {
					bus := i
					if driverFree {
						// i440FX/PIIX3 and q35/ICH9 provide ide.0 and ide.1
						// (two devices each); Windows guests need IDE.
						bus = i / 2
					}
					diskArgs = append(diskArgs,
						"-drive", fmt.Sprintf("id=disk%d,if=none,format=raw,file=%s,cache=none", i, raw),
						"-device", fmt.Sprintf("ide-hd,bus=ide.%d,drive=disk%d,bootindex=%d", bus, i, i+1),
					)
				}
			} else {
				for i, raw := range rawDisks {
					diskArgs = append(diskArgs,
						"-drive", fmt.Sprintf("id=disk%d,if=none,format=raw,file=%s,cache=none", i, raw),
						"-device", fmt.Sprintf("virtio-blk-pci,drive=disk%d,bootindex=%d", i, i+1),
					)
				}
			}
			a.emitLog("linux-vm", fmt.Sprintf("Booting %s from physical device(s) %s (%s)", name, strings.Join(rawDisks, ", "), fw))
		} else {
			// Windows images (and any VM explicitly requesting UEFI) need an OVMF
			// pflash pair; the qcow2 disk then boots via the guest's UEFI loader.
			if strings.EqualFold(strings.TrimSpace(conf.Firmware), "uefi") {
				codePath, varsPath, err := windowsInstallFirmware(vmDir, conf.Installed)
				if err != nil {
					return err
				}
				firmwareArgs = append(firmwareArgs,
					"-drive", "if=pflash,format=raw,readonly=on,file="+codePath,
					"-drive", "if=pflash,format=raw,file="+varsPath,
				)
			}
			diskPath := filepath.Join(vmDir, "disk.qcow2")
			cacheArg := ""
			if c := linuxNormalizeDiskCache(conf.DiskCache); c != "default" {
				cacheArg = ",cache=" + c
			}
			ctrl := strings.ToLower(strings.TrimSpace(conf.DiskController))
			if ctrl == "ide" || driverFree {
				// Windows/DOS guests have no native virtio-blk driver; expose the
				// qcow2 disk over an IDE controller so the boot loader can use it.
				ideBus := "ide.2"
				if driverFree {
					ideBus = "ide.0" // keep the boot disk on the primary IDE channel
				}
				diskArgs = append(diskArgs,
					"-drive", "id=disk,if=none,format=qcow2,file="+diskPath+cacheArg,
					"-device", "ide-hd,bus="+ideBus+",drive=disk,bootindex=1",
				)
			} else {
				diskArgs = append(diskArgs,
					"-drive", "id=disk,if=none,format=qcow2,file="+diskPath+cacheArg,
					"-device", "virtio-blk-pci,drive=disk,bootindex=1",
				)
			}
		}
		args = []string{
			"-name", name,
			"-machine", machineArg,
			"-cpu", cpuArg,
			"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", smpCPUs, smpCPUs),
			"-m", fmt.Sprintf("%dM", conf.MemoryMiB),
		}
		if driverFree {
			args = append(args, "-rtc", "base=localtime")
		}
		args = append(args, firmwareArgs...)
		args = append(args, diskArgs...)
		if !conf.Installed && conf.RawDisk == "" && iso != "" {
			cdBus := "ide.0"
			if driverFree {
				cdBus = "ide.1" // ide.0 holds the system disk for Windows guests
			}
			args = append(args,
				"-drive", "id=cd0,if=none,format=raw,readonly=on,media=cdrom,file="+iso,
				"-device", "ide-cd,bus="+cdBus+",drive=cd0,bootindex=0",
			)
		}
		args = append(args, linuxVMExtraCDArgs(name, conf)...)
		nicModel := "virtio-net-pci"
		if driverFree {
			nicModel = "e1000" // Windows ships an Intel PRO/1000 driver, but no virtio-net driver
		}
		switch normalizeLinuxNetworkMode(conf.NetworkMode) {
		case "off":
			// no NIC
		case "bridge":
			bridge := strings.TrimSpace(conf.Bridge)
			if bridge == "" {
				return fmt.Errorf("桥接网络未选择宿主机网桥")
			}
			if err := ensureLinuxBridgeHelper(bridge); err != nil {
				return err
			}
			// QEMU's bundled helper under the user data root is not setuid and has
			// no ACL; point bridge networking at the system helper instead so the
			// VM actually starts with a bridged tap.
			args = append(args,
				"-netdev", "bridge,id=net0,br="+bridge+",helper="+linuxSystemBridgeHelper,
				"-device", nicModel+",netdev=net0",
			)
		default:
			args = append(args,
				"-netdev", "user,id=net0,ipv6=off",
				"-device", nicModel+",netdev=net0",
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
		if driverFree {
			// Windows XP/7 and Android-x86 have no out-of-the-box USB 3.0 (xHCI)
			// driver, but ship USB 1.1 UHCI and USB HID mouse drivers. Attach an
			// absolute-positioning usb-tablet on UHCI so the guest cursor maps 1:1
			// to the host pointer instead of feeling laggy/floaty.
			uhci := "ich9-usb-uhci1" // q35/ICH9
			if legacyPC {
				uhci = "piix3-usb-uhci" // i440FX/PIIX3
			}
			args = append(args,
				"-device", uhci+",id=uhci",
				"-device", "usb-kbd,id=kbd,bus=uhci.0",
				"-device", "usb-tablet,id=tablet,bus=uhci.0",
			)
		} else {
			args = append(args,
				"-device", "qemu-xhci,id=xhci",
				"-device", "usb-kbd,id=kbd,bus=xhci.0",
				"-device", "usb-tablet,id=tablet,bus=xhci.0",
			)
		}
		gfxBackend := conf.Graphics
		if driverFree {
			// Windows and Android-x86 media have no vmware-svga / qxl / virtio-vga
			// drivers; standard VGA is built into every one of them.
			gfxBackend = "vga"
		}
		gfxDevice := linuxGraphicsDevice(gfxBackend, resW, resH)
		for i := 0; i < displays; i++ {
			args = append(args, "-device", gfxDevice)
		}
		if conf.Audio && linuxVMPulseAvailable() {
			args = append(args, "-audiodev", "pa,id=snd0")
			if legacyPC {
				// XP and Android-x86 ship an AC97 driver; Intel HDA came later.
				// ich9-intel-hda is also unavailable on the i440FX machine.
				args = append(args, "-device", "AC97,audiodev=snd0")
			} else {
				args = append(args, "-device", "ich9-intel-hda", "-device", "hda-duplex,audiodev=snd0")
			}
		}
		args = append(args,
			"-k", "en-us",
			"-display", displayArg,
			"-vnc", fmt.Sprintf("127.0.0.1:%d,websocket=%d,share=force-shared", vncDisplay, vncWSPort),
			"-serial", "file:"+filepath.Join(vmDir, "logs", "serial.log"),
			"-msg", "timestamp=on",
			"-monitor", "none",
			"-qmp", "unix:"+qmpSock+",server=on,wait=off",
			"-pidfile", pidFile,
		)
		if extra := strings.TrimSpace(conf.ExtraArgs); extra != "" {
			args = append(args, qmp.SplitArgs(extra)...)
		}
	}

	if lf, err := os.OpenFile(filepath.Join(vmDir, "logs", "qemu.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		profile := "standard"
		if iosGuest {
			profile = "ios-arm64"
		} else if xpMode {
			profile = "winxp-compat"
		}
		_, _ = fmt.Fprintf(lf, "%s linux-vm: starting %s (profile=%s)\nQEMU: %s %s\n", time.Now().Format(time.RFC3339), name, profile, qemuPath, strings.Join(args, " "))
		_ = lf.Close()
	}
	cmd := exec.Command(qemuPath, args...)
	env := removeEnv(os.Environ(), "REIMS_VGPU_WINDOW")
	env = setEnv(env, "REIMS_VGPU_LOG", "warn")
	// Pass the selected host Vulkan ICD to QEMU / reims-vgpu so the "显卡"
	// choice in Advanced settings actually selects the physical GPU.
	if gpu := strings.TrimSpace(conf.GPU); gpu != "" && !strings.EqualFold(gpu, "auto") {
		if st, err := os.Stat(gpu); err == nil && !st.IsDir() && strings.HasSuffix(strings.ToLower(gpu), ".json") {
			env = setEnv(env, "VK_ICD_FILENAMES", gpu)
			env = setEnv(env, "VK_DRIVER_FILES", gpu)
		}
	}
	if os.Getenv("DISPLAY") == "" {
		env = setEnv(env, "DISPLAY", ":0")
	}
	if nativeWindow {
		// Force GTK/SDL onto X11 so xembed can reparent QEMU's window into the
		// app window even when a Wayland session is available.
		env = setEnv(env, "GDK_BACKEND", "x11")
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
		return fmt.Errorf("Linux 虚拟机启动后立即退出: %v", err)
	case <-time.After(time.Second):
	}
	console := linuxVMConsole{VNCDisplay: vncDisplay, VNCPort: vncPort, WSPort: vncWSPort, PID: cmd.Process.Pid, NativeWindow: nativeWindow}
	if data, marshalErr := json.Marshal(console); marshalErr == nil {
		_ = os.WriteFile(filepath.Join(vmDir, "console.json"), data, 0o644)
	}
	a.emitLog("linux-vm", "Started Linux VM "+name)
	a.afterLinuxVMChange()
	return nil
}
