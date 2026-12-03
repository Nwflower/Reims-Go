//go:build windows

package host

import (
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

const (
	// WinHvPlatformDefs.h capability & partition property codes.
	whvCapFeatures                = 0x00000001
	whvCapProcessorPerfmon        = 0x00001009
	whvCapVmxBasic                = 0x00002000
	whvPropNestedVirtualization   = 0x00000004
	whvPropLocalApicEmulationMode = 0x00001005
	whvPropProcessorCount         = 0x00001fff
	whvLocalApicModeX2Apic        = 2

	processQueryLimitedInfo = 0x1000
)

var procGetProcessTimes = kernel32.NewProc("GetProcessTimes")

// probeWHPXCapabilities 在免提权临时分区中检测中断控制器和嵌套特征，
// 可以创建临时 vCPU 查询 CPUID，但不执行客体指令。
func probeWHPXCapabilities() WHPXCapabilities {
	var caps WHPXCapabilities
	mod := syscall.NewLazyDLL("WinHvPlatform.dll")
	if err := mod.Load(); err != nil {
		return caps
	}
	getCap := mod.NewProc("WHvGetCapability")
	createPart := mod.NewProc("WHvCreatePartition")
	deletePart := mod.NewProc("WHvDeletePartition")
	setProp := mod.NewProc("WHvSetPartitionProperty")
	if getCap.Find() != nil || createPart.Find() != nil || deletePart.Find() != nil || setProp.Find() != nil {
		return caps
	}

	var perfmon uint64
	var written uint32
	hr, _, _ := getCap.Call(
		uintptr(whvCapProcessorPerfmon),
		uintptr(unsafe.Pointer(&perfmon)),
		uintptr(unsafe.Sizeof(perfmon)),
		uintptr(unsafe.Pointer(&written)),
	)
	caps.ModernOS = int32(hr) >= 0

	var features uint64
	hr, _, _ = getCap.Call(
		uintptr(whvCapFeatures),
		uintptr(unsafe.Pointer(&features)),
		uintptr(unsafe.Sizeof(features)),
		uintptr(unsafe.Pointer(&written)),
	)
	hasApicBit := int32(hr) >= 0 && (features&(1<<1)) != 0
	hasApicProcs := mod.NewProc("WHvSetVirtualProcessorInterruptControllerState2").Find() == nil &&
		mod.NewProc("WHvRequestInterrupt").Find() == nil
	caps.APICEmulation = hasApicBit && hasApicProcs

	var part uintptr
	hr, _, _ = createPart.Call(uintptr(unsafe.Pointer(&part)))
	if int32(hr) < 0 || part == 0 {
		return caps
	}
	defer deletePart.Call(part)

	var propBuf [24]byte
	// ProcessorCount = 1
	propBuf[0] = 1
	hr, _, _ = setProp.Call(part, uintptr(whvPropProcessorCount), uintptr(unsafe.Pointer(&propBuf[0])), uintptr(len(propBuf)))
	if int32(hr) < 0 {
		return caps
	}

	if caps.APICEmulation {
		var mode uint32 = whvLocalApicModeX2Apic
		hr, _, _ = setProp.Call(part, uintptr(whvPropLocalApicEmulationMode), uintptr(unsafe.Pointer(&mode)), uintptr(unsafe.Sizeof(mode)))
		caps.KernelIrqchipAvailable = int32(hr) >= 0
	}

	// Probe WHvPartitionPropertyCodeNestedVirtualization (same property that
	// fails with hr=0x80370302 WHV_E_UNKNOWN_PROPERTY on some Windows 11 builds).
	var nestedBuf [24]byte
	nestedBuf[0] = 1
	hr, _, _ = setProp.Call(part, uintptr(whvPropNestedVirtualization), uintptr(unsafe.Pointer(&nestedBuf[0])), uintptr(len(nestedBuf)))
	if int32(hr) >= 0 {
		caps.NestedVirtProperty = true
		var vmxBasic uint64
		hr, _, _ = getCap.Call(whvCapVmxBasic, uintptr(unsafe.Pointer(&vmxBasic)), unsafe.Sizeof(vmxBasic), uintptr(unsafe.Pointer(&written)))
		caps.NestedVMX = caps.KernelIrqchipAvailable && int32(hr) >= 0 && vmxBasic != 0
		probeNestedSVM(mod, part, &caps)
	} else {
		caps.NestedVirtProbeError = fmt.Sprintf("0x%08x", uint32(hr))
	}
	return caps
}

// probeNestedSVM 查询已启用嵌套虚拟化的临时分区，不执行客体指令。
// WHvGetVirtualProcessorCpuidOutput 返回客体实际可见的特征，不能用宿主 CPUID 代替。
func probeNestedSVM(mod *syscall.LazyDLL, part uintptr, caps *WHPXCapabilities) {
	setup := mod.NewProc("WHvSetupPartition")
	createVP := mod.NewProc("WHvCreateVirtualProcessor")
	deleteVP := mod.NewProc("WHvDeleteVirtualProcessor")
	cpuid := mod.NewProc("WHvGetVirtualProcessorCpuidOutput")
	for _, proc := range []*syscall.LazyProc{setup, createVP, deleteVP, cpuid} {
		if proc.Find() != nil {
			return
		}
	}
	hr, _, _ := setup.Call(part)
	if int32(hr) < 0 {
		caps.NestedVirtProbeError = fmt.Sprintf("setup: 0x%08x", uint32(hr))
		return
	}
	hr, _, _ = createVP.Call(part, 0, 0)
	if int32(hr) < 0 {
		caps.NestedVirtProbeError = fmt.Sprintf("create-vp: 0x%08x", uint32(hr))
		return
	}
	defer deleteVP.Call(part, 0)
	query := func(leaf uint32) ([4]uint32, bool) {
		var out [4]uint32
		hr, _, _ := cpuid.Call(part, 0, uintptr(leaf), 0, uintptr(unsafe.Pointer(&out)))
		if int32(hr) < 0 {
			caps.NestedVirtProbeError = fmt.Sprintf("cpuid: 0x%08x", uint32(hr))
		}
		return out, int32(hr) >= 0
	}
	features, ok := query(0x80000001)
	if !ok || features[2]&(1<<2) == 0 {
		return
	}
	svm, ok := query(0x8000000a)
	caps.NestedNPT = ok && svm[3]&1 != 0
	caps.NestedSVM = ok && svm[1] > 0 && caps.NestedNPT && caps.KernelIrqchipAvailable
}

// ProcessCPUTime returns total kernel + user CPU time consumed by pid.
func ProcessCPUTime(pid uint32) (time.Duration, bool) {
	if pid == 0 {
		return 0, false
	}
	h, _, _ := procOpenProcess.Call(uintptr(processQueryLimitedInfo), 0, uintptr(pid))
	if h == 0 {
		return 0, false
	}
	defer procCloseHandle.Call(h)

	var creation, exit, kernel, user syscall.Filetime
	r, _, _ := procGetProcessTimes.Call(
		h,
		uintptr(unsafe.Pointer(&creation)),
		uintptr(unsafe.Pointer(&exit)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r == 0 {
		return 0, false
	}
	total100ns := (uint64(kernel.HighDateTime)<<32 | uint64(kernel.LowDateTime)) +
		(uint64(user.HighDateTime)<<32 | uint64(user.LowDateTime))
	return time.Duration(total100ns) * 100 * time.Nanosecond, true
}
