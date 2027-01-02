//go:build windows

package budget

import (
	"math"
	"syscall"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/host/paging"
)

const mibBytes = 1024 * 1024

var (
	psapiDLL                 = syscall.NewLazyDLL("psapi.dll")
	procGetPerformanceInfo   = psapiDLL.NewProc("GetPerformanceInfo")
	kernel32MemDLL           = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32MemDLL.NewProc("GlobalMemoryStatusEx")
)

type performanceInformation struct {
	CB                uint32
	_                 uint32 // padding on 64-bit before SIZE_T
	CommitTotal       uintptr
	CommitLimit       uintptr
	CommitPeak        uintptr
	PhysicalTotal     uintptr
	PhysicalAvailable uintptr
	SystemCache       uintptr
	KernelTotal       uintptr
	KernelPaged       uintptr
	KernelNonpaged    uintptr
	PageSize          uintptr
	HandleCount       uint32
	ProcessCount      uint32
	ThreadCount       uint32
}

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

func samplePagefileGrowthMiB() uint64 {
	files, err := paging.ProbePagingFiles()
	if err != nil || len(files) == 0 {
		return 0
	}
	growthGB := paging.PagingFileGrowthGB(files)
	if growthGB <= 0 || math.IsNaN(growthGB) || math.IsInf(growthGB, 0) {
		return 0
	}
	return uint64(math.Floor(growthGB * 1024))
}

func sampleGetPerformanceInfo() (physAvailMiB, commitFreeNowMiB uint64, ok bool) {
	if err := procGetPerformanceInfo.Find(); err != nil {
		return 0, 0, false
	}
	var pi performanceInformation
	pi.CB = uint32(unsafe.Sizeof(pi))
	r, _, _ := procGetPerformanceInfo.Call(uintptr(unsafe.Pointer(&pi)), uintptr(pi.CB))
	if r == 0 || pi.PageSize == 0 {
		return 0, 0, false
	}
	pageBytes := uint64(pi.PageSize)
	physAvailMiB = (uint64(pi.PhysicalAvailable) * pageBytes) / mibBytes
	var commitFreePages uint64
	if pi.CommitLimit > pi.CommitTotal {
		commitFreePages = uint64(pi.CommitLimit - pi.CommitTotal)
	}
	commitFreeNowMiB = (commitFreePages * pageBytes) / mibBytes
	return physAvailMiB, commitFreeNowMiB, true
}

func sampleGlobalMemoryStatusEx() (physAvailMiB, commitFreeNowMiB uint64, ok bool) {
	var ms memoryStatusEx
	ms.Length = uint32(unsafe.Sizeof(ms))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms)))
	if r == 0 || ms.TotalPhys == 0 {
		return 0, 0, false
	}
	return ms.AvailPhys / mibBytes, ms.AvailPageFile / mibBytes, true
}

// SampleHost collects current Windows physical and commit headroom in MiB
// using GetPerformanceInfo with GlobalMemoryStatusEx fallback, plus independent
// paging-file growth headroom without double-counting.
func SampleHost() Sample {
	growthMiB := samplePagefileGrowthMiB()
	if phys, commitFree, ok := sampleGetPerformanceInfo(); ok {
		return Sample{
			Known:             true,
			Source:            "get_performance_info",
			PhysAvailNowMiB:   phys,
			CommitFreeNowMiB:  commitFree,
			PagefileGrowthMiB: growthMiB,
		}
	}
	if phys, commitFree, ok := sampleGlobalMemoryStatusEx(); ok {
		return Sample{
			Known:             true,
			Source:            "global_memory_status_ex",
			PhysAvailNowMiB:   phys,
			CommitFreeNowMiB:  commitFree,
			PagefileGrowthMiB: growthMiB,
		}
	}
	return Sample{Known: false, Source: "unknown"}
}
