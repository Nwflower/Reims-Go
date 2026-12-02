package vmstart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVMNestedVirtRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if cfg, err := ReadVMNestedVirt(dir); err != nil || cfg.Enabled {
		t.Fatalf("a VM without the file: %+v, %v", cfg, err)
	}
	if err := SaveVMNestedVirt(dir, VMNestedVirtConfig{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if cfg, err := ReadVMNestedVirt(dir); err != nil || !cfg.Enabled {
		t.Fatalf("after switching on: %+v, %v", cfg, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != vmNestedVirtConfigFile {
		t.Fatalf("the VM directory after saving: %v, %v", entries, err)
	}
	if err := SaveVMNestedVirt(dir, VMNestedVirtConfig{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, vmNestedVirtConfigFile)); !os.IsNotExist(err) {
		t.Fatalf("switching off left the file behind: %v", err)
	}
	if err := SaveVMNestedVirt(dir, VMNestedVirtConfig{}); err != nil {
		t.Fatalf("switching an off VM off again: %v", err)
	}
	if err := SaveVMNestedVirt("", VMNestedVirtConfig{Enabled: true}); err == nil {
		t.Fatal("an empty VM directory was accepted")
	}
}

func TestReadVMNestedVirtReportsADamagedFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, vmNestedVirtConfigFile), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadVMNestedVirt(dir)
	if err == nil || !strings.Contains(err.Error(), vmNestedVirtConfigFile) {
		t.Fatalf("a damaged file must be reported with its path: %v", err)
	}
}
