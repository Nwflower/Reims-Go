package stambhadriver

import (
	"strings"
	"testing"
)

func TestStambhaOptionsDefaultsDevelopmentRestoreForIPSW(t *testing.T) {
	ipswDefault, err := stambhaOptions(map[string]any{
		"restore_ipsw": `C:\Images\UniversalMac_27.2.1_26B131_Restore.ipsw`,
		"memory":       "16G",
		"cpus":         8,
	})
	if err != nil {
		t.Fatalf("stambhaOptions default IPSW failed: %v", err)
	}
	if !ipswDefault.DevelopmentRestore {
		t.Fatal("expected development_restore to default to true when restore_ipsw is set")
	}

	ipswStock, err := stambhaOptions(map[string]any{
		"restore_ipsw":        `C:\Images\UniversalMac_27.2.1_26B131_Restore.ipsw`,
		"development_restore": false,
		"memory":              "16G",
		"cpus":                8,
	})
	if err != nil {
		t.Fatalf("stambhaOptions explicit stock IPSW failed: %v", err)
	}
	if ipswStock.DevelopmentRestore {
		t.Fatal("expected explicit development_restore=false to remain false")
	}

	manualDefault, err := stambhaOptions(map[string]any{
		"boot_volume": `C:\Media\boot`,
		"raw_disk":    `C:\Media\system.qcow2`,
		"memory":      "16G",
		"cpus":        8,
	})
	if err != nil {
		t.Fatalf("stambhaOptions manual boot_volume failed: %v", err)
	}
	if manualDefault.DevelopmentRestore {
		t.Fatal("manual boot_volume creation must not enable development_restore")
	}

	if _, err := stambhaOptions(map[string]any{
		"boot_volume":         `C:\Media\boot`,
		"development_restore": true,
		"memory":              "16G",
	}); err == nil || !strings.Contains(err.Error(), "IPSW") {
		t.Fatalf("expected error when development_restore=true without IPSW, got %v", err)
	}
}

func TestStambhaOptionsMemoryMinimumsAndDiskSpace(t *testing.T) {
	if _, err := stambhaOptions(map[string]any{"memory": "4G", "cpus": 8}); err == nil {
		t.Fatal("expected 4G memory to be rejected below Stambha 8G floor")
	}
	if got, err := stambhaOptions(map[string]any{"memory": "8G", "cpus": 8}); err != nil || got.MemoryMiB != 8192 {
		t.Fatalf("manual 8G memory = %d MiB, err = %v; want 8192 MiB", got.MemoryMiB, err)
	}
	if _, err := stambhaOptions(map[string]any{
		"restore_ipsw": `C:\Images\UniversalMac_27.2.1_26B131_Restore.ipsw`,
		"memory":       "8G",
		"cpus":         8,
	}); err == nil || !strings.Contains(err.Error(), "12 GB") {
		t.Fatalf("expected 8G IPSW install to require at least 12 GB, got %v", err)
	}
	if got, err := stambhaOptions(map[string]any{
		"restore_ipsw": `C:\Images\UniversalMac_27.2.1_26B131_Restore.ipsw`,
		"memory":       "12G",
		"cpus":         8,
	}); err != nil || got.MemoryMiB != 12288 {
		t.Fatalf("12G IPSW memory = %d MiB, err = %v; want 12288 MiB", got.MemoryMiB, err)
	}
	if err := checkRestoreDiskSpace(60); err == nil || !strings.Contains(err.Error(), "86 GB") {
		t.Fatalf("expected low disk space error for 60 GB free, got %v", err)
	}
	if err := checkRestoreDiskSpace(95); err != nil {
		t.Fatalf("unexpected error for 95 GB free: %v", err)
	}
}
