package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLinuxVMDiskIsEFI(t *testing.T) {
	qemuImg, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	if out, err := exec.Command(qemuImg, "create", "-f", "qcow2", disk, "64M").CombinedOutput(); err != nil {
		t.Fatalf("create: %v %s", err, out)
	}
	if linuxVMDiskIsEFI(dir, qemuImg) {
		t.Fatal("blank disk falsely detected as EFI")
	}
	// Write a GPT header at LBA 1.
	head, err := os.CreateTemp("", "gpt-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(head.Name())
	raw := make([]byte, 1024)
	copy(raw[512:], "EFI PART")
	if err := os.WriteFile(head.Name(), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(qemuImg, "dd", "-f", "raw", "-O", "qcow2",
		"bs=512", "count=2", "if="+head.Name(), "of="+disk).CombinedOutput(); err != nil {
		t.Fatalf("dd: %v %s", err, out)
	}
	if !linuxVMDiskIsEFI(dir, qemuImg) {
		t.Fatal("GPT disk not detected as EFI")
	}
}
