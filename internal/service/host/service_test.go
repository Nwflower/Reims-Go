package host

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestValidateAndCheckDataRoot(t *testing.T) {
	if err := ValidateDataRoot("", i18n.EnUS); err == nil {
		t.Fatal("expected error for empty path")
	}
	if err := ValidateDataRoot("relative/path", i18n.EnUS); err == nil {
		t.Fatal("expected error for relative path")
	}
	dir := t.TempDir()
	if err := ValidateDataRoot(filepath.Join(dir, "a,b"), i18n.EnUS); err == nil {
		t.Fatal("expected error for comma in path")
	}
	if err := ValidateDataRoot(dir, i18n.EnUS); err != nil {
		t.Fatalf("valid dir rejected: %v", err)
	}
	if err := CheckWritable(dir); err != nil {
		t.Fatalf("CheckWritable failed: %v", err)
	}
	check := CheckDataRoot(dir, i18n.EnUS)
	if check.Error != "" || check.HasConfig {
		t.Fatalf("unexpected initial CheckDataRoot: %+v", check)
	}
	if err := os.WriteFile(filepath.Join(dir, "reims-go.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if check = CheckDataRoot(dir, i18n.EnUS); !check.HasConfig {
		t.Fatal("expected HasConfig=true when reims-go.json exists")
	}
}

func TestBuildHostFactsAndDoctorSnapshot(t *testing.T) {
	rep := host.Report{
		OS:             "windows",
		Arch:           "amd64",
		WHPX:           host.WHPXReady,
		RecommendedGPU: &host.GPUInfo{Kind: "discrete"},
		MemorySpec:     &host.HostMemorySpec{SpeedMHz: 5600, MemoryType: 34},
	}
	facts := BuildHostFacts(rep, []string{"vgpu"})
	if facts["host.gpu_kind"] != "discrete" || facts["host.memory_speed_mhz"] != 5600 {
		t.Fatalf("unexpected facts: %+v", facts)
	}

	cfg := &config.Config{DataRoot: t.TempDir()}
	snap := InspectDoctor(context.Background(), cfg, dataroot.Status{Dir: cfg.DataRoot}, func(context.Context) *host.AppleVirtualizationStatus {
		return &host.AppleVirtualizationStatus{Ready: true}
	})
	if snap.Host.AppleVirtualization == nil || !snap.Host.AppleVirtualization.Ready {
		t.Fatalf("expected probed AppleVirtualization status, got %+v", snap.Host.AppleVirtualization)
	}
}
