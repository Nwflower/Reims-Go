//go:build windows

package host

import (
	"encoding/binary"
	"errors"
	"maps"
	"math/bits"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func encodeTestCPUSets(records []cpuSetRecord) []byte {
	const size = 32
	buf := make([]byte, len(records)*size)
	for i, rec := range records {
		b := buf[i*size : (i+1)*size]
		binary.LittleEndian.PutUint32(b[:4], size)
		binary.LittleEndian.PutUint32(b[8:12], 256+uint32(rec.lp))
		binary.LittleEndian.PutUint16(b[12:14], rec.group)
		b[14], b[15], b[16], b[17], b[18] = rec.lp, rec.core, rec.llc, rec.numa, rec.eff
	}
	return buf
}

func TestClassifyHybridTopology358H(t *testing.T) {
	// Measured on an Intel Core Ultra X7 358H with two efficiency classes.
	var cores []processorCore
	var cpuSets []cpuSetRecord
	for lp := byte(0); lp < 16; lp++ {
		rec := cpuSetRecord{lp: lp, core: lp}
		switch {
		case lp < 4:
			rec.eff = 1
		case lp >= 12:
			rec.llc = 12
		}
		cores = append(cores, processorCore{eff: rec.eff, mask: uint64(1) << lp})
		cpuSets = append(cpuSets, rec)
	}

	for _, variant := range []string{"measured records", "reordered records and relabeled caches"} {
		t.Run(variant, func(t *testing.T) {
			records := slices.Clone(cpuSets)
			if variant != "measured records" {
				slices.Reverse(records)
				for i := range records {
					records[i].llc ^= 0xAF
				}
			}
			buf := encodeTestCPUSets(records)
			for i, rec := range records {
				if (rec.lp >= 4 && rec.lp <= 7) || rec.lp >= 12 {
					buf[i*32+19] = 1 // Parked
				}
			}
			topo := classifyHybridTopology(cores, coreEfficiencyClasses(cores), parseCPUSets(buf))
			assert358HTopology(t, topo)
		})
	}
}

func assert358HTopology(t *testing.T, topo hybridTopology) {
	t.Helper()
	if topo.phys != 16 || topo.pCount != 4 || topo.eCount != 8 || topo.lpeCount != 4 ||
		topo.pMask != 0x000F || topo.nonLPEMask != 0x0FFF {
		t.Fatalf("358H topology = %+v", topo)
	}
	if !slices.Equal(topo.pLPs, []int{0, 1, 2, 3}) ||
		!slices.Equal(topo.eLPs, []int{4, 5, 6, 7, 8, 9, 10, 11}) ||
		!slices.Equal(topo.nonLPELPs, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}) {
		t.Fatalf("358H LPs: P=%v E=%v non-LPE=%v", topo.pLPs, topo.eLPs, topo.nonLPELPs)
	}
	wantTiers := []string{"p", "p", "p", "p", "e", "e", "e", "e", "e", "e", "e", "e", "lpe", "lpe", "lpe", "lpe"}
	if len(topo.cpus) != len(wantTiers) {
		t.Fatalf("358H logical topology = %+v", topo.cpus)
	}
	for lp, cpu := range topo.cpus {
		if cpu.Index != lp || cpu.Tier != wantTiers[lp] || cpu.SMT {
			t.Errorf("LP %d = %+v, want tier %s and no SMT", lp, cpu, wantTiers[lp])
		}
	}
}

func isCoreUltra358HTestHost() bool {
	if !isIntelProcessor() {
		return false
	}
	name, _ := regReadString(hkeyLocalMachine, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "ProcessorNameString")
	return strings.Contains(name, "Ultra X7") && strings.Contains(name, "358H")
}

func TestProbeHybridTopology358H(t *testing.T) {
	if !isCoreUltra358HTestHost() || runtime.NumCPU() != 16 {
		t.Skip("requires a Core Ultra X7 358H with all 16 logical CPUs")
	}
	topo, ok := probeHybridTopology()
	if !ok {
		t.Fatal("Windows processor topology unavailable")
	}
	if topo.phys != 16 || topo.pCount != 4 || topo.eCount != 8 || topo.lpeCount != 4 ||
		bits.OnesCount64(topo.pMask) != 4 || bits.OnesCount64(topo.nonLPEMask) != 12 || topo.nonLPEMask&topo.pMask != topo.pMask {
		t.Fatalf("358H topology = %+v", topo)
	}
	t.Logf("Windows topology: P=%d E=%d LP-E=%d PCoreMask=0x%04X NonLPEMask=0x%04X",
		topo.pCount, topo.eCount, topo.lpeCount, topo.pMask, topo.nonLPEMask)
}

func TestClassifyHybridTopologyIntelThreeTierTwoClass(t *testing.T) {
	// Intel mobile 3-tier layout (6P/12T + 8E + 2LP-E, e.g. Meteor Lake) when
	// Windows reports only two EfficiencyClass values and isolates LP-E LLC.
	var cores []processorCore
	var cpuSets []cpuSetRecord
	for p := byte(0); p < 6; p++ {
		lp0, lp1 := p*2, p*2+1
		cores = append(cores, processorCore{eff: 1, mask: (uint64(1) << lp0) | (uint64(1) << lp1)})
		cpuSets = append(cpuSets,
			cpuSetRecord{lp: lp0, core: lp0, llc: 0, eff: 1},
			cpuSetRecord{lp: lp1, core: lp0, llc: 0, eff: 1},
		)
	}
	for lp := byte(12); lp < 20; lp++ {
		cores = append(cores, processorCore{eff: 0, mask: uint64(1) << lp})
		cpuSets = append(cpuSets, cpuSetRecord{lp: lp, core: lp, llc: 0, eff: 0})
	}
	for lp := byte(20); lp < 22; lp++ {
		cores = append(cores, processorCore{eff: 0, mask: uint64(1) << lp})
		cpuSets = append(cpuSets, cpuSetRecord{lp: lp, core: lp, llc: 20, eff: 0})
	}
	topo := classifyHybridTopology(cores, coreEfficiencyClasses(cores), parseCPUSets(encodeTestCPUSets(cpuSets)))
	if topo.phys != 16 || topo.pCount != 6 || topo.eCount != 8 || topo.lpeCount != 2 ||
		topo.pMask != 0x000FFF || topo.nonLPEMask != 0x0FFFFF {
		t.Fatalf("topology = %+v", topo)
	}
	if len(topo.pLPs) != 12 || len(topo.eLPs) != 8 || len(topo.nonLPELPs) != 20 {
		t.Fatalf("LPs: P=%d E=%d non-LPE=%d", len(topo.pLPs), len(topo.eLPs), len(topo.nonLPELPs))
	}
}

func TestClassifyHybridTopologyEfficiencyClasses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		classes    []byte
		llcs       []byte
		wantTiers  []string
		pMask      uint64
		nonLPEMask uint64
	}{
		{"one class", []byte{3, 3, 3, 3}, []byte{0, 0, 2, 2}, []string{"standard", "standard", "standard", "standard"}, 0xF, 0},
		{"one cache", []byte{3, 2, 2, 2}, []byte{0, 0, 0, 0}, []string{"p", "e", "e", "e"}, 0x1, 0},
		{"disjoint P and E caches", []byte{3, 2, 2, 2}, []byte{0, 1, 2, 2}, []string{"p", "e", "e", "e"}, 0x1, 0},
		{"both cache domains are mixed", []byte{3, 2, 3, 2}, []byte{0, 0, 2, 2}, []string{"p", "e", "p", "e"}, 0x5, 0},
		{"separate low caches beside a shared cache", []byte{3, 2, 2, 2}, []byte{0, 0, 2, 3}, []string{"p", "e", "lpe", "lpe"}, 0x1, 0x3},
		{"three classes use lowest", []byte{3, 2, 1, 2}, []byte{0, 0, 0, 2}, []string{"p", "e", "lpe", "e"}, 0x1, 0xB},
		{"four classes use lowest", []byte{3, 2, 1, 0}, []byte{0, 0, 0, 0}, []string{"p", "e", "e", "lpe"}, 0x1, 0x7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cores []processorCore
			var records []cpuSetRecord
			for lp, eff := range tc.classes {
				cores = append(cores, processorCore{eff: eff, mask: uint64(1) << lp})
				records = append(records, cpuSetRecord{lp: byte(lp), core: byte(lp), llc: tc.llcs[lp], eff: eff})
			}
			topo := classifyHybridTopology(cores, coreEfficiencyClasses(cores), records)
			if topo.pMask != tc.pMask || topo.nonLPEMask != tc.nonLPEMask || len(topo.cpus) != len(tc.wantTiers) {
				t.Fatalf("topology = %+v", topo)
			}
			for lp, want := range tc.wantTiers {
				if topo.cpus[lp].Tier != want {
					t.Errorf("LP %d = %s, want %s", lp, topo.cpus[lp].Tier, want)
				}
			}
		})
	}
}

func TestClassifyHybridTopologyCPUSets(t *testing.T) {
	cores := []processorCore{{eff: 2, mask: 0x9}, {mask: 0x2}, {mask: 0xC0}}
	classes := coreEfficiencyClasses(cores)
	records := []cpuSetRecord{
		{lp: 0, core: 7, llc: 4, numa: 2, eff: 2},
		{lp: 3, core: 7, llc: 4, numa: 2, eff: 2},
		{lp: 1, core: 3, llc: 4, numa: 2},
		{lp: 6, core: 9, llc: 8, numa: 2},
		{lp: 7, core: 9, llc: 8, numa: 2},
	}
	t.Run("SMT with sparse logical indices", func(t *testing.T) {
		topo := classifyHybridTopology(cores, classes, records)
		if topo.phys != 3 || topo.pCount != 1 || topo.eCount != 1 || topo.lpeCount != 1 ||
			topo.pMask != 0x9 || topo.nonLPEMask != 0xB || !slices.Equal(topo.nonLPELPs, []int{0, 1, 3}) {
			t.Fatalf("topology = %+v", topo)
		}
		want := []LogicalCPUInfo{
			{Index: 0, CoreIndex: 0, Tier: "p", SMT: true},
			{Index: 1, CoreIndex: 1, Tier: "e"},
			{Index: 3, CoreIndex: 0, Tier: "p", SMT: true},
			{Index: 6, CoreIndex: 2, Tier: "lpe", SMT: true},
			{Index: 7, CoreIndex: 2, Tier: "lpe", SMT: true},
		}
		if !slices.Equal(topo.cpus, want) {
			t.Fatalf("logical CPUs = %+v, want %+v", topo.cpus, want)
		}
	})
	want := classifyHybridTopology(cores, classes, nil)
	if want.pCount != 1 || want.eCount != 2 || want.lpeCount != 0 || want.pMask != 0x9 || want.nonLPEMask != 0 {
		t.Fatalf("topology without CPU Sets = %+v", want)
	}
	for _, tc := range []struct {
		name string
		edit func([]cpuSetRecord) []cpuSetRecord
	}{
		{"missing LP", func(r []cpuSetRecord) []cpuSetRecord { return r[:4] }},
		{"extra LP", func(r []cpuSetRecord) []cpuSetRecord {
			return append(r, cpuSetRecord{lp: 4, core: 6, llc: 8, numa: 2})
		}},
		{"duplicate LP", func(r []cpuSetRecord) []cpuSetRecord { return append(r, r[0]) }},
		{"LP outside mask", func(r []cpuSetRecord) []cpuSetRecord { r[4].lp = 64; return r }},
		{"cross-group caches", func(r []cpuSetRecord) []cpuSetRecord { r[3].group = 1; r[4].group = 1; return r }},
		{"cross-NUMA caches", func(r []cpuSetRecord) []cpuSetRecord { r[3].numa = 3; r[4].numa = 3; return r }},
		{"split SMT cache", func(r []cpuSetRecord) []cpuSetRecord { r[4].llc = 9; return r }},
		{"split SMT efficiency", func(r []cpuSetRecord) []cpuSetRecord { r[4].eff = 2; return r }},
		{"CPU Set efficiency differs from physical core", func(r []cpuSetRecord) []cpuSetRecord { r[2].eff = 2; return r }},
		{"split SMT core index", func(r []cpuSetRecord) []cpuSetRecord { r[4].core = 10; return r }},
		{"core index reused across physical cores", func(r []cpuSetRecord) []cpuSetRecord { r[2].core = 7; return r }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyHybridTopology(cores, classes, tc.edit(slices.Clone(records)))
			if got.pCount != want.pCount || got.eCount != want.eCount || got.lpeCount != want.lpeCount ||
				got.pMask != want.pMask || got.nonLPEMask != want.nonLPEMask ||
				!slices.Equal(got.nonLPELPs, want.nonLPELPs) || !slices.Equal(got.cpus, want.cpus) {
				t.Fatalf("topology = %+v, want two-class fallback %+v", got, want)
			}
		})
	}
}

func TestParseCPUSetsSizesAndTypes(t *testing.T) {
	first := cpuSetRecord{group: 0x105, lp: 17, core: 19, llc: 2, numa: 4, eff: 6}
	last := cpuSetRecord{lp: 31, core: 29, llc: 3, numa: 1, eff: 7}
	buf := append(encodeTestCPUSets([]cpuSetRecord{first}), make([]byte, 8)...)
	binary.LittleEndian.PutUint32(buf[:4], 40)
	unknown := []byte{12, 0, 0, 0, 1, 0, 0, 0, 9, 9, 9, 9}
	buf = append(buf, unknown...)
	buf = append(buf, encodeTestCPUSets([]cpuSetRecord{last})...)
	if got := parseCPUSets(buf); !slices.Equal(got, []cpuSetRecord{first, last}) {
		t.Fatalf("CPU Sets = %+v", got)
	}
}

func TestMalformedCPUSetsFallback(t *testing.T) {
	cores := []processorCore{{eff: 1, mask: 1}, {mask: 2}, {mask: 4}}
	classes := coreEfficiencyClasses(cores)
	valid := encodeTestCPUSets([]cpuSetRecord{{eff: 1}, {lp: 1, core: 1}, {lp: 2, core: 2, llc: 2}})
	if topo := classifyHybridTopology(cores, classes, parseCPUSets(valid)); topo.lpeCount != 1 {
		t.Fatalf("valid fixture does not infer LP-E: %+v", topo)
	}
	for _, tc := range []struct {
		name string
		tail []byte
	}{
		{"truncated header", []byte{32, 0, 0, 0, 0, 0, 0}},
		{"truncated CPU Set", valid[:31]},
		{"undersized CPU Set", append([]byte{31}, valid[1:31]...)},
		{"zero size", make([]byte, 8)},
		{"size below header", []byte{7, 0, 0, 0, 0, 0, 0, 0}},
		{"size exceeds buffer", []byte{0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := parseCPUSets(append(slices.Clone(valid), tc.tail...))
			if len(records) != 0 {
				t.Fatalf("partial CPU Sets accepted: %+v", records)
			}
			topo := classifyHybridTopology(cores, classes, records)
			if topo.pCount != 1 || topo.eCount != 2 || topo.lpeCount != 0 || topo.pMask != 1 || topo.nonLPEMask != 0 {
				t.Fatalf("topology = %+v, want two-class fallback", topo)
			}
		})
	}
}

func TestParseProcessorCoresGroupRange(t *testing.T) {
	buf := make([]byte, 96)
	for i := 0; i < len(buf); i += 48 {
		binary.LittleEndian.PutUint32(buf[i+4:i+8], 48)
		binary.LittleEndian.PutUint16(buf[i+30:i+32], 1)
	}
	buf[9], buf[32], buf[48+32] = 1, 1, 2
	want := []processorCore{{eff: 1, mask: 1}, {mask: 2}}
	if cores, matchable := parseProcessorCores(buf); !matchable || !slices.Equal(cores, want) {
		t.Fatalf("group 0: cores=%+v matchable=%t", cores, matchable)
	}
	buf[48+40] = 1
	if cores, matchable := parseProcessorCores(buf); matchable || !slices.Equal(cores, want) {
		t.Fatalf("group 1: cores=%+v matchable=%t", cores, matchable)
	}
	buf[48+40], buf[48+30] = 0, 2
	if cores, matchable := parseProcessorCores(buf); matchable || !slices.Equal(cores, want) {
		t.Fatalf("two group masks: cores=%+v matchable=%t", cores, matchable)
	}
	if cores, matchable := parseProcessorCores(buf[:95]); matchable || !slices.Equal(cores, want[:1]) {
		t.Fatalf("truncated record: cores=%+v matchable=%t", cores, matchable)
	}
}

func TestIsActiveDevNodeStatus(t *testing.T) {
	cases := []struct {
		name   string
		status uint32
		want   bool
	}{
		{
			name:   "started healthy adapter",
			status: windows.DN_NT_DRIVER | windows.DN_NT_ENUMERATOR | windows.DN_DISABLEABLE | windows.DN_STARTED | windows.DN_DRIVER_LOADED,
			want:   true,
		},
		{
			name:   "started multi-function adapter ignores aliased bits",
			status: windows.DN_STARTED | windows.DN_MF_PARENT | windows.DN_MF_CHILD | windows.DN_NEEDS_LOCKING,
			want:   true,
		},
		{
			name:   "phantom or zero status",
			status: 0,
			want:   false,
		},
		{
			name:   "driver loaded but not started",
			status: windows.DN_DRIVER_LOADED | windows.DN_DISABLEABLE,
			want:   false,
		},
		{
			name:   "disabled in device manager",
			status: windows.DN_DISABLEABLE | windows.DN_HAS_PROBLEM,
			want:   false,
		},
		{
			name:   "started with problem flag",
			status: windows.DN_STARTED | windows.DN_HAS_PROBLEM,
			want:   false,
		},
		{
			name:   "pending removal",
			status: windows.DN_STARTED | windows.DN_WILL_BE_REMOVED,
			want:   false,
		},
	}
	for _, tc := range cases {
		if got := isActiveDevNodeStatus(tc.status); got != tc.want {
			t.Errorf("%s: isActiveDevNodeStatus(0x%X) = %v, want %v", tc.name, tc.status, got, tc.want)
		}
	}
}

func TestFilterActiveDisplayAdaptersAndReadRegistryGPUs(t *testing.T) {
	const (
		activeStatus   = windows.DN_NT_DRIVER | windows.DN_NT_ENUMERATOR | windows.DN_DISABLEABLE | windows.DN_STARTED | windows.DN_DRIVER_LOADED
		disabledStatus = windows.DN_DISABLEABLE | windows.DN_HAS_PROBLEM
		removingStatus = activeStatus | windows.DN_WILL_BE_REMOVED
	)
	cls := func(idx string) string {
		return `SYSTEM\CurrentControlSet\Control\Class\` + displayClass + `\` + idx
	}

	// Simulate registry keys including an unplugged (phantom) NVIDIA GPU at 0001
	// whose DriverStore nv-vk64.json still exists on disk, a disabled NVIDIA GPU
	// at 0002, an ejecting NVIDIA GPU at 0003, a virtual adapter at 0005, and
	// two real active GPUs at 0007 and 0042 (index >= 32).
	reg := map[string]map[string]string{
		cls("0001"): {
			"DriverDesc":       "NVIDIA GeForce RTX 3080",
			"VulkanDriverName": `C:\DriverStore\nv_old\nv-vk64.json`,
			"MatchingDeviceId": `pci\ven_10de&dev_2206`,
			"DriverVersion":    "32.0.15.6636",
		},
		cls("0002"): {
			"DriverDesc":       "NVIDIA GeForce RTX 4070",
			"VulkanDriverName": `C:\DriverStore\nv_dis\nv-vk64.json`,
			"MatchingDeviceId": `pci\ven_10de&dev_2786`,
			"DriverVersion":    "32.0.15.6636",
		},
		cls("0003"): {
			"DriverDesc":       "NVIDIA GeForce RTX 4060",
			"VulkanDriverName": `C:\DriverStore\nv_rem\nv-vk64.json`,
			"MatchingDeviceId": `pci\ven_10de&dev_2882`,
			"DriverVersion":    "32.0.15.6636",
		},
		cls("0004"): {
			"DriverDesc":       "NVIDIA GeForce GTX 1080",
			"VulkanDriverName": `C:\DriverStore\nv_err\nv-vk64.json`,
			"MatchingDeviceId": `pci\ven_10de&dev_1b80`,
		},
		cls("0005"): {
			"DriverDesc":       "Todesk Virtual Display Adapter",
			"MatchingDeviceId": `Root\tdIdd`,
		},
		cls("0006"): {
			"DriverDesc":       "Intel(R) Arc(TM) A770 Graphics",
			"VulkanDriverName": `C:\DriverStore\missing\igvk64.json`,
			"MatchingDeviceId": `pci\ven_8086&dev_56a0`,
		},
		cls("0007"): {
			"DriverDesc":       "Intel(R) UHD Graphics 770",
			"VulkanDriverName": `C:\DriverStore\intel\igvk64.json`,
			"MatchingDeviceId": `pci\ven_8086&dev_4680`,
			"DriverVersion":    "31.0.101.5590",
		},
		cls("0042"): {
			"DriverDesc":       "AMD Radeon RX 7900 XTX",
			"VulkanDriverName": `C:\DriverStore\amd\amd-vulkan64.json`,
			"MatchingDeviceId": `PCI\VEN_1002&DEV_744C&REV_C8`,
			"DriverVersion":    "32.0.11024.2",
		},
	}
	existingFiles := map[string]bool{
		`C:\DriverStore\nv_old\nv-vk64.json`:   true,
		`C:\DriverStore\nv_dis\nv-vk64.json`:   true,
		`C:\DriverStore\nv_rem\nv-vk64.json`:   true,
		`C:\DriverStore\nv_err\nv-vk64.json`:   true,
		`C:\DriverStore\intel\igvk64.json`:     true,
		`C:\DriverStore\amd\amd-vulkan64.json`: true,
	}

	// Only present PnP devices appear here (0001 phantom NVIDIA GPU is absent).
	records := []displayAdapterRecord{
		{instanceID: `PCI\VEN_10DE&DEV_2786\0`, driverKey: displayClass + `\0002`, status: disabledStatus, statusOK: true},
		{instanceID: `PCI\VEN_10DE&DEV_2882\0`, driverKey: displayClass + `\0003`, status: removingStatus, statusOK: true},
		{instanceID: `PCI\VEN_10DE&DEV_1B80\0`, driverKey: displayClass + `\0004`, status: activeStatus, statusOK: false},
		{instanceID: `ROOT\DISPLAY\0000`, driverKey: displayClass + `\0005`, status: activeStatus, statusOK: true},
		{instanceID: `PCI\VEN_8086&DEV_56A0\0`, driverKey: displayClass + `\0006`, status: activeStatus, statusOK: true},
		{instanceID: `DISPLAY\CUSTOM\0`, driverKey: displayClass + `\0042`, status: activeStatus, statusOK: true},
		{instanceID: `PCI\VEN_8086&DEV_4680\0`, driverKey: displayClass + `\0007`, status: activeStatus, statusOK: true},
		{instanceID: `PCI\VEN_8086&DEV_4680\0`, driverKey: strings.ToUpper(displayClass) + `\0007`, status: activeStatus, statusOK: true},
		{instanceID: `PCI\VEN_10DE&DEV_9999\0`, driverKey: `..\bad`, status: activeStatus, statusOK: true},
	}

	adapters := filterActiveDisplayAdapters(records)
	gpus := readRegistryGPUs(
		adapters,
		func(subKey, valueName string) (string, bool) {
			v, ok := reg[subKey][valueName]
			return v, ok
		},
		func(path string) bool {
			return existingFiles[path]
		},
	)
	if len(gpus) != 2 {
		t.Fatalf("expected 2 active GPUs, got %d: %+v", len(gpus), gpus)
	}
	if gpus[0].Name != "Intel(R) UHD Graphics 770" || gpus[0].VendorID != "8086" || gpus[0].DeviceID != "4680" || gpus[0].Kind != GPUIntegrated {
		t.Fatalf("unexpected gpus[0]: %+v", gpus[0])
	}
	if gpus[1].Name != "AMD Radeon RX 7900 XTX" || gpus[1].VendorID != "1002" || gpus[1].DeviceID != "744c" || gpus[1].Kind != GPUDiscrete {
		t.Fatalf("unexpected gpus[1]: %+v", gpus[1])
	}
}

func TestLiveGPUsExcludeInactiveDisplayAdapters(t *testing.T) {
	active := activeDisplayAdapters()
	activeKeys := make(map[string]bool, len(active))
	activePCI := make(map[string]bool, len(active))
	for _, a := range active {
		activeKeys[strings.ToLower(a.driverKey)] = true
		if a.vendorID != "" && a.deviceID != "" {
			activePCI[a.vendorID+":"+a.deviceID] = true
		}
	}

	guid, err := windows.GUIDFromString(displayClass)
	if err != nil {
		t.Fatalf("GUIDFromString: %v", err)
	}
	allDevs, err := windows.SetupDiGetClassDevsEx(&guid, "", 0, 0, 0, "")
	if err != nil {
		t.Fatalf("SetupDiGetClassDevsEx(all): %v", err)
	}
	defer allDevs.Close()

	inactiveOnlyPCI := make(map[string]string)
	for i := 0; ; i++ {
		dev, err := allDevs.EnumDeviceInfo(i)
		if err != nil {
			break
		}
		val, _ := allDevs.DeviceRegistryProperty(dev, windows.SPDRP_DRIVER)
		driverKey, _ := val.(string)
		driverKey = strings.Trim(strings.TrimSpace(driverKey), `\`)
		if driverKey != "" && activeKeys[strings.ToLower(driverKey)] {
			continue
		}
		id, _ := allDevs.DeviceInstanceID(dev)
		ven, devID := ParsePCIIDs(id)
		if (ven == "" || devID == "") && driverKey != "" && !strings.Contains(driverKey, "..") {
			matchID, _ := regReadString(hkeyLocalMachine, `SYSTEM\CurrentControlSet\Control\Class\`+driverKey, "MatchingDeviceId")
			v2, d2 := ParsePCIIDs(matchID)
			if ven == "" {
				ven = v2
			}
			if devID == "" {
				devID = d2
			}
		}
		if ven == "" || devID == "" {
			continue
		}
		pci := ven + ":" + devID
		if !activePCI[pci] {
			inactiveOnlyPCI[pci] = id
		}
	}

	for _, g := range probeActiveRegistryGPUs() {
		if g.VulkanICD == "" || !isRegularFile(g.VulkanICD) {
			t.Errorf("active registry GPU %q has invalid VulkanICD %q", g.Name, g.VulkanICD)
		}
	}

	probed := ProbeVulkanGPUs()
	for _, g := range probed {
		if g.VendorID == "" || g.DeviceID == "" {
			continue
		}
		pci := strings.ToLower(g.VendorID) + ":" + strings.ToLower(g.DeviceID)
		if id, bad := inactiveOnlyPCI[pci]; bad {
			t.Errorf("ProbeVulkanGPUs included inactive/unplugged GPU %q (%s, instance %s): %+v", g.Name, pci, id, g)
		}
	}
	if len(inactiveOnlyPCI) > 0 {
		t.Logf("verified %d inactive/phantom display adapter PCI ID(s) excluded from ProbeVulkanGPUs (%d active GPUs returned)", len(inactiveOnlyPCI), len(probed))
	}
}

func TestMissingDriverPackages(t *testing.T) {
	candidates := []adapterManifest{
		{"10de:28e0", "nvidia.json"},
		{"10de:28e0", "nvidia.json"},
		{"8086:1234", "intel.json"},
		{"1002:5678", "amd-a.json"},
		{"1002:5678", "amd-b.json"},
		{"1002:5678", "amd-a.json"},
	}
	visible := []VulkanDeviceProbe{{VendorID: 0x8086, DeviceID: 0x1234}}
	got := missingDriverPackages(candidates, visible)
	if !maps.Equal(got, map[string]string{"10de:28e0": "nvidia.json"}) {
		t.Fatalf("expected only the missing unambiguous device, got %v", got)
	}
}

func TestWindowsProcessAffinityAndTopology(t *testing.T) {
	pid := uint32(os.Getpid())
	procMask, sysMask, err := GetProcessAffinityMask(pid)
	if err != nil {
		t.Fatalf("GetProcessAffinityMask(self=%d): %v", pid, err)
	}
	if procMask == 0 || sysMask == 0 {
		t.Fatalf("unexpected zero masks: proc=0x%X sys=0x%X", procMask, sysMask)
	}
	if procMask&sysMask != procMask {
		t.Fatalf("procMask 0x%X is not subset of sysMask 0x%X", procMask, sysMask)
	}

	tempDir := t.TempDir()
	rep := Inspect(tempDir)
	allowedDriveTypes := []string{"ssd", "hdd", "usb", "removable", "network", "unknown"}
	if !slices.Contains(allowedDriveTypes, rep.DataRootDriveType) {
		t.Fatalf("unexpected DataRootDriveType %q for %s", rep.DataRootDriveType, tempDir)
	}
	if len(rep.CPUTopology) == 0 {
		t.Fatalf("expected non-empty CPUTopology on Windows")
	}
	if len(rep.GPUs) > 0 {
		for _, g := range rep.GPUs {
			if g.Compat == "" {
				t.Errorf("GPU %q missing Compat grade: %+v", g.Name, g)
			}
			t.Logf("probed GPU: name=%q kind=%s pci=%s:%s drv=%s vk=%s compat=%s (%s %s)",
				g.Name, g.Kind, g.VendorID, g.DeviceID, g.DriverVersion, g.VulkanVersion, g.Compat, g.CompatCode, g.CompatDetail)
		}
	}
	for i, c := range rep.CPUTopology {
		if i > 0 && c.Index <= rep.CPUTopology[i-1].Index {
			t.Fatalf("CPUTopology not strictly sorted at %d: %+v", i, rep.CPUTopology)
		}
		if c.Tier == "" {
			t.Fatalf("empty tier for CPU %d", c.Index)
		}
	}
}

func TestProbeDisplaysNoCallbackLeak(t *testing.T) {
	// Go's Windows syscall callback table holds at most 2000 permanent entries.
	// Exceeding 2000 iterations verifies probeDisplays reuses a single callback slot.
	for i := 0; i < 2100; i++ {
		_ = probeDisplays()
	}
}

func TestDisablePowerThrottlingWithFallback(t *testing.T) {
	const (
		wantBoth = uint32(powerThrottlingExecutionSpeed | powerThrottlingIgnoreTimerResolution)
		wantExec = uint32(powerThrottlingExecutionSpeed)
	)

	t.Run("accepts combined mask on first call", func(t *testing.T) {
		var calls []uint32
		err := disablePowerThrottlingWithFallback(func(mask uint32) error {
			calls = append(calls, mask)
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(calls, []uint32{wantBoth}) {
			t.Fatalf("calls = %#x, want [%#x]", calls, wantBoth)
		}
	})

	t.Run("falls back to execution speed when 0x5 is rejected", func(t *testing.T) {
		var calls []uint32
		err := disablePowerThrottlingWithFallback(func(mask uint32) error {
			calls = append(calls, mask)
			if mask == wantBoth {
				return errors.New("ERROR_INVALID_PARAMETER")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !slices.Equal(calls, []uint32{wantBoth, wantExec}) {
			t.Fatalf("calls = %#x, want [%#x %#x]", calls, wantBoth, wantExec)
		}
	})

	t.Run("returns error when both masks fail", func(t *testing.T) {
		wantErr := errors.New("access denied")
		var calls []uint32
		err := disablePowerThrottlingWithFallback(func(mask uint32) error {
			calls = append(calls, mask)
			return wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if !slices.Equal(calls, []uint32{wantBoth, wantExec}) {
			t.Fatalf("calls = %#x, want [%#x %#x]", calls, wantBoth, wantExec)
		}
	})
}

func TestDisableProcessPowerThrottlingSelf(t *testing.T) {
	procGetProcessInformation := kernel32.NewProc("GetProcessInformation")
	if err := procGetProcessInformation.Find(); err != nil {
		t.Skipf("GetProcessInformation unavailable: %v", err)
	}

	t.Cleanup(func() {
		reset := processPowerThrottlingState{
			Version:     powerThrottlingCurrentVersion,
			ControlMask: 0,
			StateMask:   0,
		}
		_, _, _ = procSetProcessInformation.Call(
			uintptr(windows.CurrentProcess()),
			uintptr(processPowerThrottlingClass),
			uintptr(unsafe.Pointer(&reset)),
			uintptr(unsafe.Sizeof(reset)),
		)
	})

	pid := uint32(os.Getpid())
	if err := DisableProcessPowerThrottling(pid); err != nil {
		t.Fatalf("DisableProcessPowerThrottling(%d): %v", pid, err)
	}

	state := processPowerThrottlingState{
		Version: powerThrottlingCurrentVersion,
	}
	r, _, err := procGetProcessInformation.Call(
		uintptr(windows.CurrentProcess()),
		uintptr(processPowerThrottlingClass),
		uintptr(unsafe.Pointer(&state)),
		uintptr(unsafe.Sizeof(state)),
	)
	if r == 0 {
		t.Fatalf("GetProcessInformation(ProcessPowerThrottling): %v", err)
	}
	if state.ControlMask&powerThrottlingExecutionSpeed == 0 {
		t.Fatalf("ControlMask = 0x%X, want bit 0x%X set", state.ControlMask, powerThrottlingExecutionSpeed)
	}
	if state.StateMask&(powerThrottlingExecutionSpeed|powerThrottlingIgnoreTimerResolution) != 0 {
		t.Fatalf("StateMask = 0x%X, want bits 0x%X clear", state.StateMask, powerThrottlingExecutionSpeed|powerThrottlingIgnoreTimerResolution)
	}
	t.Logf("ProcessPowerThrottling readback: ControlMask=0x%X StateMask=0x%X", state.ControlMask, state.StateMask)
}
