//go:build windows

package host

import (
	"encoding/binary"
	"math/bits"
	"sort"
	"unsafe"
)

type hybridTopology struct {
	phys       int
	pCount     int
	eCount     int
	lpeCount   int
	pMask      uint64
	nonLPEMask uint64
	pLPs       []int
	eLPs       []int
	nonLPELPs  []int
	cpus       []LogicalCPUInfo
}

type processorCore struct {
	eff  byte
	mask uint64
}

type cpuSetRecord struct {
	group uint16
	lp    byte
	core  byte
	llc   byte
	numa  byte
	eff   byte
}

type efficiencyClasses struct {
	count int
	min   byte
	max   byte
}

func probeHybridTopology() (hybridTopology, bool) {
	var bufLen uint32
	procGetLogicalProcessorInformationEx.Call(0, 0, uintptr(unsafe.Pointer(&bufLen)))
	if bufLen == 0 {
		return hybridTopology{}, false
	}
	buf := make([]byte, bufLen)
	r, _, _ := procGetLogicalProcessorInformationEx.Call(
		0, // RelationProcessorCore
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r == 0 {
		return hybridTopology{}, false
	}
	cores, matchable := parseProcessorCores(buf[:bufLen])
	if len(cores) == 0 {
		return hybridTopology{}, false
	}
	classes := coreEfficiencyClasses(cores)
	var cpuSets []cpuSetRecord
	if classes.count == 2 && matchable && isIntelProcessor() {
		cpuSets = readCPUSets()
	}
	return classifyHybridTopology(cores, classes, cpuSets), true
}

func isIntelProcessor() bool {
	// On Intel 3-tier mobile hybrid CPUs (e.g. Meteor Lake, Arrow Lake-H,
	// Panther Lake), Windows can report only two EfficiencyClass tiers while
	// placing LP-E cores in a separate low-efficiency-only LLC domain beside
	// the shared P+E LLC domain.
	vendor, _ := regReadString(hkeyLocalMachine, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "VendorIdentifier")
	return vendor == "GenuineIntel"
}

func parseProcessorCores(buf []byte) ([]processorCore, bool) {
	var cores []processorCore
	matchable := true
	for len(buf) >= 48 {
		size := binary.LittleEndian.Uint32(buf[4:8])
		if size < 48 || uint64(size) > uint64(len(buf)) {
			return cores, false
		}
		// Affinity masks in this package address only processor group 0.
		if binary.LittleEndian.Uint16(buf[30:32]) != 1 || binary.LittleEndian.Uint16(buf[40:42]) != 0 {
			matchable = false
		}
		cores = append(cores, processorCore{eff: buf[9], mask: binary.LittleEndian.Uint64(buf[32:40])})
		buf = buf[size:]
	}
	return cores, matchable && len(buf) == 0
}

func coreEfficiencyClasses(cores []processorCore) efficiencyClasses {
	classes := efficiencyClasses{min: 0xFF}
	var seen [256]bool
	for _, c := range cores {
		classes.min = min(classes.min, c.eff)
		classes.max = max(classes.max, c.eff)
		if !seen[c.eff] {
			seen[c.eff] = true
			classes.count++
		}
	}
	return classes
}

func readCPUSets() []cpuSetRecord {
	if procGetSystemCpuSetInformation.Find() != nil {
		return nil
	}
	var bufLen uint32
	procGetSystemCpuSetInformation.Call(0, 0, uintptr(unsafe.Pointer(&bufLen)), 0, 0)
	if bufLen == 0 {
		return nil
	}
	buf := make([]byte, bufLen)
	r, _, _ := procGetSystemCpuSetInformation.Call(
		uintptr(unsafe.Pointer(&buf[0])), uintptr(bufLen), uintptr(unsafe.Pointer(&bufLen)), 0, 0,
	)
	if r == 0 {
		return nil
	}
	return parseCPUSets(buf[:bufLen])
}

func parseCPUSets(buf []byte) []cpuSetRecord {
	var records []cpuSetRecord
	for len(buf) != 0 {
		if len(buf) < 8 {
			return nil
		}
		size := binary.LittleEndian.Uint32(buf[:4])
		if size < 8 || uint64(size) > uint64(len(buf)) {
			return nil
		}
		if binary.LittleEndian.Uint32(buf[4:8]) == 0 { // CpuSetInformation
			if size < 32 {
				return nil
			}
			records = append(records, cpuSetRecord{
				group: binary.LittleEndian.Uint16(buf[12:14]),
				lp:    buf[14],
				core:  buf[15],
				llc:   buf[16],
				numa:  buf[17],
				eff:   buf[18],
			})
		}
		buf = buf[size:]
	}
	return records
}

func lowPowerCacheMask(cores []processorCore, cpuSets []cpuSetRecord, maxEff byte) uint64 {
	if len(cpuSets) == 0 {
		return 0
	}
	numa := cpuSets[0].numa
	var byLP [64]cpuSetRecord
	// Consume each logical CPU exactly once when matching the physical core masks.
	var remaining uint64
	for _, rec := range cpuSets {
		if rec.group != 0 || rec.numa != numa || rec.lp >= 64 {
			return 0
		}
		bit := uint64(1) << rec.lp
		if remaining&bit != 0 {
			return 0
		}
		byLP[rec.lp] = rec
		remaining |= bit
	}

	const (
		performance = 1 << iota
		efficient
	)
	var seenCore [256]bool
	var cacheTiers [256]byte
	var cacheMasks [256]uint64
	for _, c := range cores {
		if c.mask == 0 || remaining&c.mask != c.mask {
			return 0
		}
		remaining &^= c.mask
		first := byLP[bits.TrailingZeros64(c.mask)]
		if seenCore[first.core] {
			return 0
		}
		seenCore[first.core] = true
		for mask := c.mask; mask != 0; mask &= mask - 1 {
			rec := byLP[bits.TrailingZeros64(mask)]
			if rec.core != first.core || rec.llc != first.llc || rec.eff != c.eff {
				return 0
			}
		}
		cacheMasks[first.llc] |= c.mask
		if c.eff == maxEff {
			cacheTiers[first.llc] |= performance
		} else {
			cacheTiers[first.llc] |= efficient
		}
	}
	if remaining != 0 {
		return 0
	}
	// A low-efficiency-only cache is useful evidence only alongside a shared P+E cache.
	var lpeMask uint64
	sharedCache := false
	for index, tiers := range cacheTiers {
		switch tiers {
		case performance | efficient:
			sharedCache = true
		case efficient:
			lpeMask |= cacheMasks[index]
		}
	}
	if !sharedCache {
		return 0
	}
	return lpeMask
}

func classifyHybridTopology(cores []processorCore, classes efficiencyClasses, cpuSets []cpuSetRecord) hybridTopology {
	var lpeMask uint64
	if classes.count == 2 {
		lpeMask = lowPowerCacheMask(cores, cpuSets, classes.max)
	}
	topo := hybridTopology{phys: len(cores)}
	var eMask uint64
	for coreIdx, c := range cores {
		tier := "standard"
		switch {
		case c.eff == classes.max:
			topo.pCount++
			topo.pMask |= c.mask
			topo.nonLPEMask |= c.mask
			if classes.count >= 2 {
				tier = "p"
			}
		case (classes.count >= 3 && c.eff == classes.min) || lpeMask&c.mask != 0:
			topo.lpeCount++
			tier = "lpe"
		default:
			topo.eCount++
			eMask |= c.mask
			topo.nonLPEMask |= c.mask
			tier = "e"
		}
		smt := bits.OnesCount64(c.mask) > 1
		for i := 0; i < 64; i++ {
			if c.mask&(uint64(1)<<uint(i)) != 0 {
				topo.cpus = append(topo.cpus, LogicalCPUInfo{
					Index:     i,
					CoreIndex: coreIdx,
					Tier:      tier,
					SMT:       smt,
				})
			}
		}
	}
	sort.Slice(topo.cpus, func(i, j int) bool {
		return topo.cpus[i].Index < topo.cpus[j].Index
	})
	if topo.lpeCount == 0 {
		topo.nonLPEMask = 0
	}
	for i := 0; i < 64; i++ {
		bit := uint64(1) << uint(i)
		if topo.pMask&bit != 0 {
			topo.pLPs = append(topo.pLPs, i)
		}
		if eMask&bit != 0 {
			topo.eLPs = append(topo.eLPs, i)
		}
		if topo.nonLPEMask&bit != 0 {
			topo.nonLPELPs = append(topo.nonLPELPs, i)
		}
	}
	return topo
}
