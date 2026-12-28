package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLinuxVMDiskHasBootPartition(t *testing.T) {
	qemuImg, err := exec.LookPath("qemu-img")
	if err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	if out, err := exec.Command(qemuImg, "create", "-f", "qcow2", disk, "64M").CombinedOutput(); err != nil {
		t.Fatalf("qemu-img create: %v %s", err, out)
	}
	// Blank disk has no MBR signature or partition table.
	if ok, err := linuxVMDiskHasBootPartition(dir, qemuImg); err != nil || ok {
		t.Fatalf("blank disk: ok=%v err=%v, want false", ok, err)
	}
	// Write a 512-byte MBR with 55AA signature but empty partition table
	// (the exact half-installed state that caused "not a bootable disk").
	head, err := os.CreateTemp("", "head-*.bin")
	if err != nil {
		t.Fatal(err)
	}
	mbr := make([]byte, 512)
	mbr[510], mbr[511] = 0x55, 0xAA
	if _, err := head.Write(mbr); err != nil {
		t.Fatal(err)
	}
	_ = head.Close()
	defer os.Remove(head.Name())
	if out, err := exec.Command(qemuImg, "dd", "-f", "raw", "-O", "qcow2",
		"bs=512", "count=1", "if="+head.Name(), "of="+disk).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img dd: %v %s", err, out)
	}
	if ok, err := linuxVMDiskHasBootPartition(dir, qemuImg); err != nil || ok {
		t.Fatalf("empty partition table: ok=%v err=%v, want false", ok, err)
	}
	// Add one real MBR partition entry (type 0x0b, start LBA 2048).
	mbr[0x1BE+4] = 0x0b
	mbr[0x1BE+8] = 0x00
	mbr[0x1BE+9] = 0x08 // 2048 little-endian
	if err := os.WriteFile(head.Name(), mbr, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(qemuImg, "dd", "-f", "raw", "-O", "qcow2",
		"bs=512", "count=1", "if="+head.Name(), "of="+disk).CombinedOutput(); err != nil {
		t.Fatalf("qemu-img dd: %v %s", err, out)
	}
	if ok, err := linuxVMDiskHasBootPartition(dir, qemuImg); err != nil || !ok {
		t.Fatalf("valid partition table: ok=%v err=%v, want true", ok, err)
	}
}
