package budget

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestEvaluateDualConstraintAndNoDoubleCounting(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	pol := DefaultPolicy()
	pol.GraphicsPoolOverheadMiB = 512

	// RuntimeOverhead = 1024 + 512 + 32 = 1568 MiB
	// SafePhys = 12000 - (1536 + 1568) = 8896 MiB
	// CommitFreeMax = 6000 + 2048 = 8048 MiB
	// SafeCommit = 8048 - (1536 + 1568) = 4944 MiB -> commit bottleneck!
	res := Evaluate(Sample{
		Known:             true,
		Source:            "get_performance_info",
		PhysAvailNowMiB:   12000,
		CommitFreeNowMiB:  6000,
		PagefileGrowthMiB: 2048,
		VRAM: &VRAMSample{
			Available: true,
			GPUName:   "Sample Discrete GPU",
			IsUMA:     false,
			BudgetMiB: 11223,
			UsageMiB:  1023,
			SampledAt: now.Add(-5 * time.Second),
		},
	}, 6144, pol, now)

	if res.Status != StatusInsufficient || res.Bottleneck != "commit" {
		t.Fatalf("Evaluate = (%s, %s), want (insufficient, commit)", res.Status, res.Bottleneck)
	}
	if res.SafeGuestPhysMiB != 8896 || res.SafeGuestCommitMiB != 4944 || res.SafeGuestRAMMiB != 4944 {
		t.Fatalf("SafeGuest = (phys=%d, commit=%d, ram=%d), want (8896, 4944, 4944)",
			res.SafeGuestPhysMiB, res.SafeGuestCommitMiB, res.SafeGuestRAMMiB)
	}
	if res.VRAMStatus != StatusOK || res.SafeDiscreteVRAMMiB != (11223-1023-384) {
		t.Fatalf("VRAM = (%s, %d), want (ok, %d)", res.VRAMStatus, res.SafeDiscreteVRAMMiB, 11223-1023-384)
	}

	// Unknown sample must return StatusUnknown (never silently pass with 0).
	unk := Evaluate(Sample{Known: false, Source: "unknown"}, 4096, pol, now)
	if unk.Status != StatusUnknown || unk.Bottleneck != "unknown" {
		t.Fatalf("unknown sample = (%s, %s), want (unknown, unknown)", unk.Status, unk.Bottleneck)
	}

	// Stale VRAM sample -> VRAMStatus unknown; UMA -> advisory without deducting system RAM.
	stale := Evaluate(Sample{
		Known:           true,
		PhysAvailNowMiB: 20000, CommitFreeNowMiB: 20000,
		VRAM: &VRAMSample{Available: true, BudgetMiB: 8192, UsageMiB: 1024, SampledAt: now.Add(-60 * time.Second)},
	}, 4096, pol, now)
	if stale.Status != StatusOK || stale.VRAMStatus != StatusUnknown || stale.VRAMNote != "stale_vram_sample" {
		t.Fatalf("stale VRAM = (%s, %s, %s)", stale.Status, stale.VRAMStatus, stale.VRAMNote)
	}

	uma := Evaluate(Sample{
		Known:           true,
		PhysAvailNowMiB: 16384, CommitFreeNowMiB: 16384,
		VRAM: &VRAMSample{Available: true, IsUMA: true, BudgetMiB: 8192, UsageMiB: 512, SampledAt: now},
	}, 8192, pol, now)
	if uma.Status != StatusOK || uma.VRAMStatus != StatusOK || uma.SafeDiscreteVRAMMiB != 0 || uma.VRAMNote != "uma_shared_heap_advisory" {
		t.Fatalf("UMA sample = %+v", uma)
	}

	// Missing VRAM timestamp MUST produce StatusUnknown (not StatusOK).
	noTS := Evaluate(Sample{
		Known:           true,
		PhysAvailNowMiB: 16384, CommitFreeNowMiB: 16384,
		VRAM: &VRAMSample{Available: true, BudgetMiB: 8192, UsageMiB: 512},
	}, 4096, pol, now)
	if noTS.VRAMStatus != StatusUnknown || noTS.VRAMNote != "missing_vram_timestamp" {
		t.Fatalf("zero-timestamp VRAM = (%s, %s), want (unknown, missing_vram_timestamp)", noTS.VRAMStatus, noTS.VRAMNote)
	}

	// Extreme GraphicsPoolOverheadMiB MUST saturate safely without uint64 wrap-around.
	ovPol := DefaultPolicy()
	ovPol.GraphicsPoolOverheadMiB = math.MaxUint64
	ov := Evaluate(Sample{Known: true, PhysAvailNowMiB: 32768, CommitFreeNowMiB: 32768}, 4096, ovPol, now)
	if ov.Status != StatusInsufficient || ov.SafeGuestRAMMiB != 0 || ov.RuntimeOverheadMiB != math.MaxUint64 {
		t.Fatalf("overflow Evaluate = %+v, want insufficient SafeGuestRAMMiB=0", ov)
	}
}

func TestHostSampleAndBestEffortTuning(t *testing.T) {
	s := SampleHost()
	if runtime.GOOS == "windows" {
		if !s.Known || s.PhysAvailNowMiB == 0 {
			t.Fatalf("Windows SampleHost = %+v, want known with positive PhysAvailNowMiB", s)
		}
		if err := SetProcessMemoryPriorityNormal(uint32(os.Getpid())); err != nil {
			t.Fatalf("SetProcessMemoryPriorityNormal(self): %v", err)
		}
	}

	root := t.TempDir()
	vmRoot := filepath.Join(root, "vms")
	vmDir := filepath.Join(vmRoot, "ubuntu-dev")
	outsideDir := filepath.Join(root, "outside")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatalf("MkdirAll vmDir: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("MkdirAll outsideDir: %v", err)
	}

	// Must reject directories outside vmRoot and vmRoot itself.
	if _, err := ApplyDirNotContentIndexed(vmRoot, outsideDir); err == nil {
		t.Fatal("expected ApplyDirNotContentIndexed outside vmRoot to fail")
	}
	if _, err := ApplyDirNotContentIndexed(vmRoot, vmRoot); err == nil {
		t.Fatal("expected ApplyDirNotContentIndexed on vmRoot itself to fail")
	}
	if err := RestoreDirNotContentIndexed(vmRoot, outsideDir, false); err == nil {
		t.Fatal("expected RestoreDirNotContentIndexed outside vmRoot to fail")
	}

	had, err := ApplyDirNotContentIndexed(vmRoot, vmDir)
	if err != nil {
		t.Fatalf("ApplyDirNotContentIndexed: %v", err)
	}
	if err := RestoreDirNotContentIndexed(vmRoot, vmDir, had); err != nil {
		t.Fatalf("RestoreDirNotContentIndexed(1): %v", err)
	}
	if err := RestoreDirNotContentIndexed(vmRoot, vmDir, had); err != nil {
		t.Fatalf("RestoreDirNotContentIndexed(2): %v", err)
	}
}
