// Package budget implements the MiB dual-constraint physical + commit + VRAM
// advisory budget model and best-effort host tuning primitives specified in
// docs/specs/native-mode-windows-v1.md §5.2.
package budget

import (
	"math"
	"time"
)

const (
	// Default budget constants in MiB per native-mode-windows-v1.md §5.2.
	DefaultHostReservePhysMiB   uint64 = 1536
	DefaultHostReserveCommitMiB uint64 = 1536
	DefaultVMMOverheadMiB       uint64 = 1024
	DefaultOverlayPeakMiB       uint64 = 32
	DefaultDWMVRAMReserveMiB    uint64 = 384
	DefaultVRAMMaxAge                  = 30 * time.Second
)

// Status classifies whether a memory or VRAM budget check passed, failed, or
// could not be sampled.
type Status string

const (
	StatusOK           Status = "ok"
	StatusInsufficient Status = "insufficient"
	StatusUnknown      Status = "unknown"
)

// VRAMSample captures an optional VK_EXT_memory_budget reading reported by the
// rendering process for a specific GPU and heap class.
type VRAMSample struct {
	Available   bool      `json:"available"`
	GPUName     string    `json:"gpu_name,omitempty"`
	IsUMA       bool      `json:"is_uma"`
	BudgetMiB   uint64    `json:"budget_mib"`
	UsageMiB    uint64    `json:"usage_mib"`
	SampledAt   time.Time `json:"sampled_at"`
}

// Sample holds raw host physical/commit headroom in MiB before applying
// reserves and runtime overhead. CommitFreeNowMiB MUST NOT already include
// PagefileGrowthMiB.
type Sample struct {
	Known             bool        `json:"known"`
	Source            string      `json:"source"` // "get_performance_info" | "global_memory_status_ex" | "proc_meminfo" | "unknown"
	PhysAvailNowMiB   uint64      `json:"phys_avail_now_mib"`
	CommitFreeNowMiB  uint64      `json:"commit_free_now_mib"`
	PagefileGrowthMiB uint64      `json:"pagefile_growth_mib"`
	VRAM              *VRAMSample `json:"vram,omitempty"`
}

// Policy parameterizes reserves and runtime overhead in MiB.
type Policy struct {
	HostReservePhysMiB      uint64
	HostReserveCommitMiB    uint64
	VMMOverheadMiB          uint64
	GraphicsPoolOverheadMiB uint64
	OverlayPeakMiB          uint64
	DWMVRAMReserveMiB       uint64
	VRAMMaxAge              time.Duration
}

// DefaultPolicy returns the frozen v1.5 Windows native-mode budget defaults.
func DefaultPolicy() Policy {
	return Policy{
		HostReservePhysMiB:   DefaultHostReservePhysMiB,
		HostReserveCommitMiB: DefaultHostReserveCommitMiB,
		VMMOverheadMiB:       DefaultVMMOverheadMiB,
		OverlayPeakMiB:       DefaultOverlayPeakMiB,
		DWMVRAMReserveMiB:    DefaultDWMVRAMReserveMiB,
		VRAMMaxAge:           DefaultVRAMMaxAge,
	}
}

// Result is the evaluated dual-constraint RAM budget plus advisory VRAM status.
type Result struct {
	Status              Status `json:"status"`
	Source              string `json:"source"`
	RequestedGuestRAM   uint64 `json:"requested_guest_ram_mib"`
	PhysAvailNowMiB     uint64 `json:"phys_avail_now_mib"`
	CommitFreeNowMiB    uint64 `json:"commit_free_now_mib"`
	PagefileGrowthMiB   uint64 `json:"pagefile_growth_mib"`
	CommitFreeMaxMiB    uint64 `json:"commit_free_max_mib"`
	RuntimeOverheadMiB  uint64 `json:"runtime_overhead_mib"`
	SafeGuestPhysMiB    uint64 `json:"safe_guest_phys_mib"`
	SafeGuestCommitMiB  uint64 `json:"safe_guest_commit_mib"`
	SafeGuestRAMMiB     uint64 `json:"safe_guest_ram_mib"`
	Bottleneck          string `json:"bottleneck,omitempty"` // "physical" | "commit" | "unknown"
	VRAMStatus          Status `json:"vram_status"`
	SafeDiscreteVRAMMiB uint64 `json:"safe_discrete_vram_mib,omitempty"`
	VRAMNote            string `json:"vram_note,omitempty"`
}

func satSub(a, b uint64) uint64 {
	if a <= b {
		return 0
	}
	return a - b
}

func satAdd(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// Evaluate computes the dual-constraint safe guest RAM ceiling in MiB and
// checks whether requestedGuestRAMMiB fits without double-counting pagefile
// growth, UMA shared memory, or overflowing uint64 addition.
func Evaluate(sample Sample, requestedGuestRAMMiB uint64, pol Policy, now time.Time) Result {
	if pol.HostReservePhysMiB == 0 && pol.HostReserveCommitMiB == 0 && pol.VMMOverheadMiB == 0 {
		pol = DefaultPolicy()
	}
	if pol.VRAMMaxAge <= 0 {
		pol.VRAMMaxAge = DefaultVRAMMaxAge
	}
	if now.IsZero() {
		now = time.Now()
	}

	res := Result{
		Source:            sample.Source,
		RequestedGuestRAM: requestedGuestRAMMiB,
		VRAMStatus:        StatusUnknown,
	}

	// Evaluate advisory VRAM independently (UMA never double-deducts system RAM).
	if sample.VRAM != nil && sample.VRAM.Available {
		if sample.VRAM.SampledAt.IsZero() {
			res.VRAMStatus = StatusUnknown
			res.VRAMNote = "missing_vram_timestamp"
		} else if age := now.Sub(sample.VRAM.SampledAt); age > pol.VRAMMaxAge || age < -5*time.Second {
			res.VRAMStatus = StatusUnknown
			res.VRAMNote = "stale_vram_sample"
		} else if sample.VRAM.IsUMA {
			res.VRAMStatus = StatusOK
			res.VRAMNote = "uma_shared_heap_advisory"
		} else {
			avail := satSub(sample.VRAM.BudgetMiB, sample.VRAM.UsageMiB)
			res.SafeDiscreteVRAMMiB = satSub(avail, pol.DWMVRAMReserveMiB)
			res.VRAMStatus = StatusOK
		}
	}

	if !sample.Known {
		res.Status = StatusUnknown
		res.Bottleneck = "unknown"
		return res
	}

	runtimeOverhead := satAdd(satAdd(pol.VMMOverheadMiB, pol.GraphicsPoolOverheadMiB), pol.OverlayPeakMiB)
	commitFreeMax := satAdd(sample.CommitFreeNowMiB, sample.PagefileGrowthMiB)
	safePhys := satSub(sample.PhysAvailNowMiB, satAdd(pol.HostReservePhysMiB, runtimeOverhead))
	safeCommit := satSub(commitFreeMax, satAdd(pol.HostReserveCommitMiB, runtimeOverhead))
	safeRAM := safePhys
	bottleneck := "physical"
	if safeCommit < safeRAM {
		safeRAM = safeCommit
		bottleneck = "commit"
	}

	res.PhysAvailNowMiB = sample.PhysAvailNowMiB
	res.CommitFreeNowMiB = sample.CommitFreeNowMiB
	res.PagefileGrowthMiB = sample.PagefileGrowthMiB
	res.CommitFreeMaxMiB = commitFreeMax
	res.RuntimeOverheadMiB = runtimeOverhead
	res.SafeGuestPhysMiB = safePhys
	res.SafeGuestCommitMiB = safeCommit
	res.SafeGuestRAMMiB = safeRAM
	res.Bottleneck = bottleneck
	if requestedGuestRAMMiB == 0 || requestedGuestRAMMiB <= safeRAM {
		res.Status = StatusOK
	} else {
		res.Status = StatusInsufficient
	}
	return res
}
