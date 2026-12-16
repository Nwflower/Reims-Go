//go:build !windows

package host

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/Nwflower/reims-go/internal/i18n"
)

// inspectHardware returns basic host facts on non-Windows machines.
// On Linux the KVM device stands in for the Windows WHPX readiness flag so the
// frontend's host-readiness check reflects the actual acceleration available
// to the reims-vgpu/QEMU runtime.
func inspectHardware(dataRoot string) Report {
	displays := probeDisplays()
	primary := PrimaryDisplayOf(displays)
	presets, rec := RecommendDisplayPresets(primary)
	hypervisor := WHPXUnsupported
	if runtime.GOOS == "linux" {
		if st, err := os.Stat("/dev/kvm"); err == nil && (st.Mode()&os.ModeCharDevice) != 0 {
			hypervisor = WHPXReady
		} else {
			hypervisor = WHPXNoHypervisor
		}
	}
	report := Report{
		OS:                    runtime.GOOS,
		Arch:                  runtime.GOARCH,
		LogicalCPUs:           runtime.NumCPU(),
		CPUTopology:           DefaultCPUTopology(runtime.NumCPU()),
		DataRoot:              dataRoot,
		Timezone:              DetectHostTimezone(),
		DeepBackingChains:     InspectVMDiskChains(dataRoot),
		WHPX:                  hypervisor,
		Displays:              displays,
		PrimaryDisplay:        primary,
		RecommendedResolution: rec,
		DisplayPresets:        presets,
		ProcessorScheduling:   probeProcessorScheduling(),
		Audio:                 ProbeAudio(),
	}
	inspectPlatformResources(&report)
	if runtime.GOOS == "linux" {
		report.GPUs = linuxProbeVulkanGPUs()
		if len(report.GPUs) > 0 {
			best := report.GPUs[0]
			report.RecommendedGPU = &best
		}
	}
	return report
}

func ConfigureVulkanDrivers() {}

// ProbeVulkanGPUs returns no adapters on hosts without Vulkan probing.
func ProbeVulkanGPUs() []GPUInfo {
	if runtime.GOOS == "linux" {
		return linuxProbeVulkanGPUs()
	}
	return nil
}

// ProbeAudio returns a non-Windows stub audio report for dev/test hosts.
func ProbeAudio() AudioInfo {
	def := "pipewire"
	if runtime.GOOS == "darwin" {
		def = "coreaudio"
	}
	return AudioInfo{OutputCount: 1, InputCount: 1, DefaultBackend: def}
}

// FreeDiskBytesAt reports free bytes for the volume holding path.
func FreeDiskBytesAt(path string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true
}

// CommitAvailGB is unknown on dev/preview hosts.
func CommitAvailGB() (float64, bool) { return 0, false }

func probeHostMemorySpec() *HostMemorySpec { return nil }

func CheckMissingLocaleFontsForUI(targetLocale string, uiLocale i18n.Locale) string { return "" }

func fileActualSize(_ string, fallback uint64) uint64 { return fallback }

// ListRawPartitions returns eligible unmounted partitions or offline whole disks.
// Currently only Windows raw device passthrough is implemented.
func ListRawPartitions(dataRoot string) ([]RawDiskCandidate, error) { return nil, nil }

// Drive is a disk a data folder could go on.
type Drive struct {
	Root       string  `json:"root"`
	FreeGB     float64 `json:"free_gb"`
	System     bool    `json:"system"`
	External   bool    `json:"external"`
	VolumeGUID string  `json:"volume_guid,omitempty"`
}

// ListDrives returns the home directory's volume on dev/preview hosts.
func ListDrives() []Drive {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	free, _ := FreeGB(home)
	return []Drive{{Root: home, FreeGB: free, System: true}}
}

// FreeGB is the free space on the volume holding path.
func FreeGB(path string) (float64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, false
	}
	return float64(st.Bavail) * float64(st.Bsize) / (1 << 30), true
}

func ResolveDirectoryVolume(dir string) (DirectoryVolume, error) {
	if invalidDirectoryPath(dir) {
		return DirectoryVolume{}, os.ErrInvalid
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return DirectoryVolume{}, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return DirectoryVolume{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return DirectoryVolume{}, err
	}
	if !info.IsDir() {
		return DirectoryVolume{}, os.ErrInvalid
	}
	return DirectoryVolume{CanonicalPath: resolved, FixedInternal: true, IsVolumeRoot: filepath.Dir(resolved) == resolved}, nil
}

// ResolveOpenDirectoryVolume verifies the path still identifies the opened directory.
func ResolveOpenDirectoryVolume(dir string, opened *os.File) (DirectoryVolume, error) {
	volume, err := ResolveDirectoryVolume(dir)
	if err != nil {
		return DirectoryVolume{}, err
	}
	info, err := os.Stat(volume.CanonicalPath)
	if err != nil {
		return DirectoryVolume{}, err
	}
	openedInfo, err := opened.Stat()
	if err != nil {
		return DirectoryVolume{}, err
	}
	if !os.SameFile(info, openedInfo) {
		return DirectoryVolume{}, os.ErrPermission
	}
	return volume, nil
}
