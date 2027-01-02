//go:build windows

package host

import (
	"debug/pe"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/host/paging"
	"golang.org/x/sys/windows"
)

var (
	kernel32                             = syscall.NewLazyDLL("kernel32.dll")
	procGetLogicalProcessorInformationEx = kernel32.NewProc("GetLogicalProcessorInformationEx")
	procGetSystemCpuSetInformation       = kernel32.NewProc("GetSystemCpuSetInformation")
	procGlobalMemoryStatusEx             = kernel32.NewProc("GlobalMemoryStatusEx")
	procDeviceIoControl                  = kernel32.NewProc("DeviceIoControl")
	procOpenProcess                      = kernel32.NewProc("OpenProcess")
	procSetProcessAffinityMask           = kernel32.NewProc("SetProcessAffinityMask")
	procGetProcessAffinityMask           = kernel32.NewProc("GetProcessAffinityMask")
	procSetProcessInformation            = kernel32.NewProc("SetProcessInformation")
	procCloseHandle                      = kernel32.NewProc("CloseHandle")

	advapi32             = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW = advapi32.NewProc("RegQueryValueExW")
	procRegCloseKey      = advapi32.NewProc("RegCloseKey")

	shell32 = syscall.NewLazyDLL("shell32.dll")
)

const (
	hkeyLocalMachine               = 0x80000002
	keyRead                        = 0x20019
	regSZ                          = 1
	regExpandSZ                    = 2
	regDWORD                       = 4
	regMultiSZ                     = 7
	processSetInformation          = 0x0200
	processQueryLimitedInformation = 0x1000
	processPowerThrottlingClass    = 4
	powerThrottlingCurrentVersion  = 1
	powerThrottlingExecutionSpeed  = 0x1
	// WinHvPlatform.h: WHvCapabilityCodeHypervisorPresent is 0x00000000.
	// 0x00000001 is WHvCapabilityCodeFeatures (a feature bitmask whose bit 0
	// is almost always set), so using it reported a running hypervisor even
	// after hypervisorlaunchtype was turned off.
	whvCapHypervisorPresent = 0x00000000
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type staticHostSnapshot struct {
	needsColdReboot bool
	topo            hybridTopology
	topoOK          bool
	memSpec         *HostMemorySpec
}

type gpuSnapshot struct {
	gpus        []GPUInfo
	probeError  string
	recommended *GPUInfo
}

var (
	staticHostOnce sync.Once
	staticHostData staticHostSnapshot

	gpuOnce sync.Once
	gpuData gpuSnapshot

	whpxCapsMu     sync.Mutex
	whpxCapsCached bool
	whpxCapsVal    WHPXCapabilities

	driveMediaMu    sync.Mutex
	driveMediaByVol = make(map[string]string)
)

// GOARCH describes the executable. An amd64 binary can also be running
// under x64 emulation on Windows on ARM.
var nativeArch = sync.OnceValue(func() string {
	var process, native uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &process, &native); err != nil {
		return runtime.GOARCH // Older Windows builds lack IsWow64Process2.
	}
	return windowsHostArch(native, runtime.GOARCH)
})

func windowsHostArch(machine uint16, fallback string) string {
	switch machine {
	case pe.IMAGE_FILE_MACHINE_ARM64:
		return "arm64"
	case pe.IMAGE_FILE_MACHINE_AMD64:
		return "amd64"
	default:
		return fallback
	}
}

// PrewarmStartup shares the first hardware probes with subsequent reports.
func PrewarmStartup() {
	getStaticHostSnapshot()
	getGPUSnapshot()
}

func getStaticHostSnapshot() staticHostSnapshot {
	staticHostOnce.Do(func() {
		topo, ok := probeHybridTopology()
		staticHostData = staticHostSnapshot{
			needsColdReboot: nativeArch() == "amd64" && probeNeedsColdRebootWorkaround(),
			topo:            topo,
			topoOK:          ok,
			memSpec:         probeHostMemorySpec(),
		}
	})
	return staticHostData
}

func getGPUSnapshot() gpuSnapshot {
	gpuOnce.Do(func() {
		gpus, err := probeVulkanGPUs()
		gpuData = gpuSnapshot{gpus: gpus, recommended: PickRecommendedGPU(gpus)}
		if err != nil {
			gpuData.probeError = err.Error()
		}
	})
	return gpuData
}

// inspectGPUs fills in the display adapters, whose first Vulkan probe loads
// every installed driver.
func inspectGPUs(rep *Report) {
	st := getGPUSnapshot()
	rep.GPUs = append([]GPUInfo(nil), st.gpus...)
	rep.VulkanProbeError = st.probeError
	if st.recommended != nil {
		cp := *st.recommended
		rep.RecommendedGPU = &cp
	}
}

func getCachedWHPXCapabilities() WHPXCapabilities {
	whpxCapsMu.Lock()
	defer whpxCapsMu.Unlock()
	if !whpxCapsCached {
		whpxCapsVal = probeWHPXCapabilities()
		whpxCapsCached = true
	}
	return whpxCapsVal
}

// inspectHardware collects Windows host capabilities other than the display
// adapters (inspectGPUs) without requiring administrator privileges.
func inspectHardware(dataRoot string) Report {
	st := getStaticHostSnapshot()
	var memSpecCopy *HostMemorySpec
	if st.memSpec != nil {
		cp := *st.memSpec
		memSpecCopy = &cp
	}
	arch := nativeArch()
	whpx, firmwareVirt := WHPXUnsupported, false
	var pending, bootLaunch string
	if platform("windows", arch).HypervisorBoot {
		whpx, firmwareVirt = probeWHPXAndFirmware()
		pending = ReadPendingHypervisorBoot(dataRoot, whpx)
		bootLaunch = ReadHypervisorBootState(dataRoot)
	}
	hvciEnabled, vbsRunning := probeDeviceGuard()
	rep := Report{
		DefenderRealtimeActive:    probeDefenderRealtime(),
		OS:                        "windows",
		Arch:                      arch,
		LogicalCPUs:               runtime.NumCPU(),
		DataRoot:                  dataRoot,
		Timezone:                  DetectHostTimezone(),
		WHPX:                      whpx,
		FirmwareVirtEnabled:       firmwareVirt,
		HVCIEnabled:               hvciEnabled,
		VBSRunning:                vbsRunning,
		PendingHypervisorBoot:     pending,
		HypervisorBootLaunch:      bootLaunch,
		NeedsColdRebootWorkaround: st.needsColdReboot,
		MemorySpec:                memSpecCopy,
	}
	if rep.WHPX == WHPXReady {
		rep.WHPXCaps = getCachedWHPXCapabilities()
	}

	if st.topoOK {
		topo := st.topo
		rep.PhysicalCores = topo.phys
		rep.PCoreCount = topo.pCount
		rep.ECoreCount = topo.eCount
		rep.LPECoreCount = topo.lpeCount
		rep.HasHybridCores = topo.eCount > 0 || topo.lpeCount > 0
		rep.PCoreMask = topo.pMask
		rep.PCoreMaskHex = fmt.Sprintf("0x%X", topo.pMask)
		rep.PCoreLogicalCPUs = append([]int(nil), topo.pLPs...)
		rep.ECoreLogicalCPUs = append([]int(nil), topo.eLPs...)
		if topo.lpeCount > 0 && topo.nonLPEMask > 0 {
			rep.NonLPEMask = topo.nonLPEMask
			rep.NonLPEMaskHex = fmt.Sprintf("0x%X", topo.nonLPEMask)
			rep.NonLPELogicalCPUs = append([]int(nil), topo.nonLPELPs...)
		}
		rep.CPUTopology = append([]LogicalCPUInfo(nil), topo.cpus...)
	}
	if len(rep.CPUTopology) == 0 {
		rep.CPUTopology = DefaultCPUTopology(rep.LogicalCPUs)
	}
	if totalGB, availGB, ok := probeMemoryGB(); ok {
		rep.TotalRAMGB = totalGB
		rep.AvailRAMGB = availGB
		rep.MemoryUsageKnown = true
	}
	if ms, ok := memoryStatus(); ok {
		rep.MemoryLoadPct = int(ms.MemoryLoad)
	}
	if limitGB, availGB, growthGB, ok := probeCommitGB(); ok {
		rep.CommitLimitGB = limitGB
		rep.CommitAvailGB = availGB
		rep.PagingFileGrowthGB = growthGB
	}
	if freeGB, ok := probeFreeDiskGB(dataRoot); ok {
		rep.FreeDiskGB = freeGB
	}
	rep.DataRootDriveType = probeDriveType(dataRoot)
	rep.DeepBackingChains = InspectVMDiskChains(dataRoot)
	rep.Displays = probeDisplays()
	rep.PrimaryDisplay = PrimaryDisplayOf(rep.Displays)
	rep.DisplayPresets, rep.RecommendedResolution = RecommendDisplayPresets(rep.PrimaryDisplay)
	rep.HiDPIAdvice = HiDPIAdvice(rep.PrimaryDisplay, rep.DisplayPresets)
	rep.FullscreenHiDPI = FullscreenStartsHiDPI(rep.PrimaryDisplay)
	rep.Audio = ProbeAudio()
	return rep
}

// SetProcessAffinityMask sets the Win32 processor affinity mask for pid.
func SetProcessAffinityMask(pid uint32, mask uint64) error {
	if mask == 0 {
		return fmt.Errorf("invalid affinity mask 0")
	}
	h, _, err := procOpenProcess.Call(uintptr(processSetInformation), 0, uintptr(pid))
	if h == 0 {
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer procCloseHandle.Call(h)
	r, _, err := procSetProcessAffinityMask.Call(h, uintptr(mask))
	if r == 0 {
		return fmt.Errorf("SetProcessAffinityMask(%d, 0x%X): %w", pid, mask, err)
	}
	return nil
}

// GetProcessAffinityMask reads the current process and system affinity masks for pid.
func GetProcessAffinityMask(pid uint32) (uint64, uint64, error) {
	h, _, err := procOpenProcess.Call(uintptr(processQueryLimitedInformation), 0, uintptr(pid))
	if h == 0 {
		return 0, 0, fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer procCloseHandle.Call(h)
	var procMask, sysMask uintptr
	r, _, err := procGetProcessAffinityMask.Call(
		h,
		uintptr(unsafe.Pointer(&procMask)),
		uintptr(unsafe.Pointer(&sysMask)),
	)
	if r == 0 {
		return 0, 0, fmt.Errorf("GetProcessAffinityMask(%d): %w", pid, err)
	}
	return uint64(procMask), uint64(sysMask), nil
}

type processPowerThrottlingState struct {
	Version     uint32
	ControlMask uint32
	StateMask   uint32
}

// DisableProcessPowerThrottling opts pid out of Windows EcoQoS execution-speed
// power throttling so background / unfocused QEMU threads are not parked onto
// efficiency or LP-E cores by the scheduler.
func DisableProcessPowerThrottling(pid uint32) error {
	if err := procSetProcessInformation.Find(); err != nil {
		return err
	}
	h, _, err := procOpenProcess.Call(uintptr(processSetInformation), 0, uintptr(pid))
	if h == 0 {
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer procCloseHandle.Call(h)
	state := processPowerThrottlingState{
		Version:     powerThrottlingCurrentVersion,
		ControlMask: powerThrottlingExecutionSpeed,
		StateMask:   0,
	}
	r, _, err := procSetProcessInformation.Call(
		h,
		uintptr(processPowerThrottlingClass),
		uintptr(unsafe.Pointer(&state)),
		uintptr(unsafe.Sizeof(state)),
	)
	if r == 0 {
		return fmt.Errorf("SetProcessInformation(ProcessPowerThrottling, %d): %w", pid, err)
	}
	return nil
}

func probeWHPXAndFirmware() (WHPXState, bool) {
	firmwareVirt := probeFirmwareVirtEnabled()
	mod := syscall.NewLazyDLL("WinHvPlatform.dll")
	if err := mod.Load(); err != nil {
		return ClassifyWHPXState(false, false, firmwareVirt), firmwareVirt
	}
	proc := mod.NewProc("WHvGetCapability")
	if err := proc.Find(); err != nil {
		return ClassifyWHPXState(false, false, firmwareVirt), firmwareVirt
	}
	var capVal uint64
	var written uint32
	hr, _, _ := proc.Call(
		uintptr(whvCapHypervisorPresent),
		uintptr(unsafe.Pointer(&capVal)),
		uintptr(unsafe.Sizeof(capVal)),
		uintptr(unsafe.Pointer(&written)),
	)
	hvPresent := int32(hr) >= 0 && (capVal&1) != 0
	return ClassifyWHPXState(true, hvPresent, firmwareVirt), hvPresent || firmwareVirt
}

// probeNeedsColdRebootWorkaround reports true on Windows hosts whose WinHvPlatform.dll
// does not export WHvResetPartition (e.g. Windows 10 19045), where in-guest warm reboots
// stall with WHPX Unexpected VP exit code 4 unless QEMU exits via -no-reboot and is
// cold-restarted in a fresh Hyper-V partition.
func probeNeedsColdRebootWorkaround() bool {
	mod := syscall.NewLazyDLL("WinHvPlatform.dll")
	if err := mod.Load(); err != nil {
		return false
	}
	return mod.NewProc("WHvResetPartition").Find() != nil
}

func probeMemoryGB() (totalGB, availGB float64, ok bool) {
	ms, ok := memoryStatus()
	if !ok {
		return 0, 0, false
	}
	const gb = 1024 * 1024 * 1024
	return float64(ms.TotalPhys) / gb, float64(ms.AvailPhys) / gb, true
}

// probeCommitGB reads the commit limit Windows can reach and the commit it can
// still grant, including what the paging files can still grow
// (CommitHeadroom). GlobalMemoryStatusEx's "page file" fields are the current
// commit limit and free commit (not the page file alone); growthGB is the
// part added on top of them. When the paging files can't be read, growth is
// taken as zero and the current values stand.
func probeCommitGB() (limitGB, availGB, growthGB float64, ok bool) {
	ms, ok := memoryStatus()
	if !ok {
		return 0, 0, 0, false
	}
	const gb = 1024 * 1024 * 1024
	limitGB, availGB = float64(ms.TotalPageFile)/gb, float64(ms.AvailPageFile)/gb
	files, err := ProbePagingFiles()
	if err != nil {
		return limitGB, availGB, 0, true
	}
	growthGB = PagingFileGrowthGB(files)
	limitGB, availGB = CommitHeadroom(limitGB, availGB, files)
	return limitGB, availGB, growthGB, true
}

func memoryStatus() (memoryStatusEx, bool) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	return ms, r != 0
}

// DefaultMemoryGB is RecommendedMemoryGB for this host as it is now, without the
// slower probes of a full Inspect.
func DefaultMemoryGB() float64 {
	var rep Report
	rep.TotalRAMGB, _, _ = probeMemoryGB()
	rep.CommitAvailGB, _ = CommitAvailGB()
	return RecommendedMemoryGB(rep)
}

// CommitAvailGB is the commit memory Windows can grant right now, paging file
// growth included (for start-time checks).
func CommitAvailGB() (float64, bool) {
	_, avail, _, ok := probeCommitGB()
	return avail, ok
}

func probeFreeDiskGB(path string) (float64, bool) { return paging.FreeDiskGB(path) }

// probeDriveType detects whether path resides on a local SSD or HDD (via
// IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS and MSFT_PhysicalDisk), USB external
// enclosure (via IOCTL_STORAGE_QUERY_PROPERTY BusTypeUsb=7), removable drive,
// or network share, reporting "unknown" rather than guessing.
func probeDriveType(path string) string {
	vol := filepath.VolumeName(path)
	if vol == "" {
		return "unknown"
	}
	root := vol + `\`
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return "unknown"
	}
	dt, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(p)))
	switch dt {
	case 2: // DRIVE_REMOVABLE
		return "removable"
	case 4: // DRIVE_REMOTE
		return "network"
	case 3: // DRIVE_FIXED
		if isUSBBusVolume(vol) {
			return "usb"
		}
		return probeFixedDriveMediaType(vol)
	default:
		return "unknown"
	}
}

func probeFixedDriveMediaType(vol string) string {
	if len(vol) < 2 || vol[1] != ':' {
		return "unknown"
	}
	key := strings.ToUpper(vol[:2])
	driveMediaMu.Lock()
	if cached, ok := driveMediaByVol[key]; ok {
		driveMediaMu.Unlock()
		return cached
	}
	driveMediaMu.Unlock()

	extents := volumeDiskNumbers(key)
	media := "unknown"
	if len(extents) > 0 {
		mediaByDisk := make(map[uint32]string, len(extents))
		for _, num := range extents {
			mediaByDisk[num] = physicalDiskMediaType(num)
		}
		media = classifyVolumeDiskMediaType(extents, mediaByDisk)
	}

	driveMediaMu.Lock()
	driveMediaByVol[key] = media
	driveMediaMu.Unlock()
	return media
}

func volumeDiskNumbers(vol string) []uint32 {
	if len(vol) < 2 || vol[1] != ':' {
		return nil
	}
	devPath, err := syscall.UTF16PtrFromString(`\\.\` + vol[:2])
	if err != nil {
		return nil
	}
	h, err := syscall.CreateFile(devPath, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil || h == syscall.InvalidHandle {
		return nil
	}
	defer syscall.CloseHandle(h)

	const ioctlVolumeGetVolumeDiskExtents = 0x00560000
	var out [1024]byte
	var returned uint32
	r, _, _ := procDeviceIoControl.Call(
		uintptr(h),
		ioctlVolumeGetVolumeDiskExtents,
		0,
		0,
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(len(out)),
		uintptr(unsafe.Pointer(&returned)),
		0,
	)
	if r == 0 || returned < 32 {
		return nil
	}
	return parseVolumeDiskExtents(out[:returned])
}

// physicalDiskMediaType asks the storage driver whether seeks on a physical
// disk cost time. Disks whose driver does not answer are "unknown".
func physicalDiskMediaType(num uint32) string {
	devPath, err := syscall.UTF16PtrFromString(fmt.Sprintf(`\\.\PhysicalDrive%d`, num))
	if err != nil {
		return "unknown"
	}
	// Access = 0 allows IOCTL_STORAGE_QUERY_PROPERTY without elevation.
	h, err := syscall.CreateFile(devPath, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil || h == syscall.InvalidHandle {
		return "unknown"
	}
	defer syscall.CloseHandle(h)

	const storageDeviceSeekPenaltyProperty = 7
	var out [12]byte // DEVICE_SEEK_PENALTY_DESCRIPTOR
	n, ok := queryStorageProperty(h, storageDeviceSeekPenaltyProperty, out[:])
	if !ok {
		return "unknown"
	}
	return parseSeekPenalty(out[:n])
}

// queryStorageProperty runs IOCTL_STORAGE_QUERY_PROPERTY for one property id
// and returns how many bytes of out the driver filled.
func queryStorageProperty(h syscall.Handle, property uint32, out []byte) (uint32, bool) {
	const ioctlStorageQueryProperty = 0x002D1400
	var query [12]byte // STORAGE_PROPERTY_QUERY: PropertyId, QueryType=0 (PropertyStandardQuery)
	binary.LittleEndian.PutUint32(query[:4], property)
	var returned uint32
	r, _, _ := procDeviceIoControl.Call(
		uintptr(h),
		ioctlStorageQueryProperty,
		uintptr(unsafe.Pointer(&query[0])),
		uintptr(len(query)),
		uintptr(unsafe.Pointer(&out[0])),
		uintptr(len(out)),
		uintptr(unsafe.Pointer(&returned)),
		0,
	)
	return returned, r != 0
}

func isUSBBusVolume(vol string) bool {
	if len(vol) < 2 || vol[1] != ':' {
		return false
	}
	devPath, err := syscall.UTF16PtrFromString(`\\.\` + vol[:2])
	if err != nil {
		return false
	}
	// Access = 0 allows metadata IOCTLs (IOCTL_STORAGE_QUERY_PROPERTY) without elevation.
	h, err := syscall.CreateFile(devPath, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil || h == syscall.InvalidHandle {
		return false
	}
	defer syscall.CloseHandle(h)

	const storageDeviceProperty = 0
	var out [512]byte
	returned, ok := queryStorageProperty(h, storageDeviceProperty, out[:])
	if !ok || returned < 32 {
		return false
	}
	// STORAGE_DEVICE_DESCRIPTOR.BusType is a 4-byte enum at offset 28; BusTypeUsb == 7.
	busType := binary.LittleEndian.Uint32(out[28:32])
	return busType == 7
}

// ProbeVulkanGPUs returns the current Vulkan adapters without using Inspect's cache.
func ProbeVulkanGPUs() []GPUInfo {
	gpus, _ := probeVulkanGPUs()
	return gpus
}

func probeVulkanGPUs() ([]GPUInfo, error) {
	// Enumerate only physically present, started, problem-free display adapters
	// via SetupAPI + CfgMgr32. Scanning Control\Class\{4d36e968-...}\0000..0031
	// directly picks up stale registry keys left behind by unplugged (phantom)
	// or disabled GPUs whose DriverStore ICD manifests still exist on disk.
	regGPUs := probeActiveRegistryGPUs()
	recovered := recoveredManifests()
	vkProbes, err := probeVulkanDevices()
	gpus := MergeRegistryAndVulkanGPUs(regGPUs, vkProbes)
	for i, gpu := range gpus {
		if gpu.VulkanICD != "" || gpu.VulkanVersion == "" {
			continue
		}
		gpus[i].VulkanICD = recovered[gpu.VendorID+":"+gpu.DeviceID]
	}
	return gpus, err
}

func regReadString(root uintptr, subKey, valueName string) (string, bool) {
	sk, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return "", false
	}
	var hKey uintptr
	r, _, _ := procRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(sk)), 0, keyRead, uintptr(unsafe.Pointer(&hKey)))
	if r != 0 {
		return "", false
	}
	defer procRegCloseKey.Call(hKey)

	vn, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return "", false
	}
	var typ, size uint32
	r, _, _ = procRegQueryValueExW.Call(hKey, uintptr(unsafe.Pointer(vn)), 0, uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&size)))
	if r != 0 || size == 0 {
		return "", false
	}
	buf := make([]uint16, (size+1)/2)
	r, _, _ = procRegQueryValueExW.Call(hKey, uintptr(unsafe.Pointer(vn)), 0, uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return "", false
	}
	if typ != regSZ && typ != regExpandSZ && typ != regMultiSZ {
		return "", false
	}
	// For REG_MULTI_SZ, take the first NUL-terminated entry (64-bit Vulkan ICD JSON).
	return strings.TrimSpace(syscall.UTF16ToString(buf)), true
}

func regReadDWORD(root uintptr, subKey, valueName string) (uint32, bool) {
	sk, err := syscall.UTF16PtrFromString(subKey)
	if err != nil {
		return 0, false
	}
	var hKey uintptr
	if r, _, _ := procRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(sk)), 0, keyRead, uintptr(unsafe.Pointer(&hKey))); r != 0 {
		return 0, false
	}
	defer procRegCloseKey.Call(hKey)
	vn, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return 0, false
	}
	var typ uint32
	var v uint32
	size := uint32(unsafe.Sizeof(v))
	r, _, _ := procRegQueryValueExW.Call(hKey, uintptr(unsafe.Pointer(vn)), 0, uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&size)))
	if r != 0 || typ != regDWORD {
		return 0, false
	}
	return v, true
}
