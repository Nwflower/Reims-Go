package reims

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRecoverSnapshotNames(t *testing.T) {
	const snapshotOffset = 512
	image := make([]byte, snapshotOffset)
	copy(image, "QFI\xfb")
	binary.BigEndian.PutUint32(image[4:8], 3)
	binary.BigEndian.PutUint32(image[60:64], 3)
	binary.BigEndian.PutUint64(image[64:72], snapshotOffset)

	for _, entry := range []struct{ id, name string }{
		{"1", "\xb0\xb2\xd7\xb0\xcd\xea\xb3\xc9"}, // 安装完成 encoded in GBK.
		{"2", "Already UTF-8 �"},
		{"3", "Before update"},
	} {
		var header [40]byte
		binary.BigEndian.PutUint16(header[12:14], uint16(len(entry.id)))
		binary.BigEndian.PutUint16(header[14:16], uint16(len(entry.name)))
		binary.BigEndian.PutUint32(header[16:20], 42)
		const extraSize = 24
		binary.BigEndian.PutUint32(header[36:40], extraSize)
		image = append(image, header[:]...)
		image = append(image, make([]byte, extraSize)...)
		image = append(image, entry.id...)
		image = append(image, entry.name...)
		image = append(image, make([]byte, (8-len(image)%8)%8)...)
	}
	disk := filepath.Join(t.TempDir(), "snapshots.qcow2")
	if err := os.WriteFile(disk, image, 0o600); err != nil {
		t.Fatal(err)
	}

	// Match metadata by ID even when the JSON entries are in a different order.
	snapshots := []DiskSnapshot{
		{ID: "3", Name: "Before update", CreatedAt: 42},
		{ID: "1", Name: "�������", CreatedAt: 42},
		{ID: "2", Name: "Already UTF-8 �", CreatedAt: 42},
	}
	if err := recoverSnapshotNamesForCodePage(disk, snapshots, 65001); err != nil || snapshots[1].Name != "�������" {
		t.Fatalf("invalid bytes in the selected code page should preserve the JSON name: %+v (%v)", snapshots[1], err)
	}
	if err := recoverSnapshotNamesForCodePage(disk, snapshots, 936); err != nil {
		t.Fatal(err)
	}
	if snapshots[0].Name != "Before update" || snapshots[1].Name != "安装完成" || snapshots[2].Name != "Already UTF-8 �" {
		t.Fatalf("snapshots = %+v", snapshots)
	}

	snapshots[1].Name, snapshots[1].CreatedAt = "�", 43
	if err := recoverSnapshotNamesForCodePage(disk, snapshots, 936); err == nil || snapshots[1].Name != "�" {
		t.Fatalf("changed snapshot must be rejected without substituting a name: %+v (%v)", snapshots[1], err)
	}

	snapshots[1].CreatedAt = 42
	if err := os.Truncate(disk, snapshotOffset+40); err != nil {
		t.Fatal(err)
	}
	if err := recoverSnapshotNamesForCodePage(disk, snapshots, 936); err == nil {
		t.Fatal("truncated snapshot entry was accepted")
	}
}

func TestRecoverSnapshotNamesSkipsValidNames(t *testing.T) {
	disk := filepath.Join(t.TempDir(), "does-not-exist.qcow2")
	snapshots := []DiskSnapshot{{ID: "1", Name: "正常 UTF-8"}}
	if err := recoverSnapshotNames(disk, snapshots); err != nil || snapshots[0].Name != "正常 UTF-8" {
		t.Fatalf("valid JSON names should not require reading the disk: %+v (%v)", snapshots, err)
	}
}

func TestSnapshotChineseNameRoundTrip(t *testing.T) {
	imageTool := os.Getenv("REIMS_GO_TEST_QEMU_IMG")
	if imageTool == "" || windows.GetACP() != 936 {
		t.Skip("requires a Windows GBK code page and REIMS_GO_TEST_QEMU_IMG")
	}

	ctx := context.Background()
	disk := filepath.Join(t.TempDir(), "test.qcow2")
	if output, err := exec.CommandContext(ctx, imageTool, "create", "-f", "qcow2", disk, "8M").CombinedOutput(); err != nil {
		t.Fatalf("create scratch image: %v (%s)", err, output)
	}
	const label = "安装完成"
	if output, err := exec.CommandContext(ctx, imageTool, "snapshot", "-c", label, disk).CombinedOutput(); err != nil {
		t.Fatalf("create a legacy snapshot: %v (%s)", err, output)
	}
	snaps, err := ListDiskSnapshots(ctx, imageTool, nil, disk)
	if err != nil || len(snaps) != 1 || snaps[0].Name != label {
		t.Fatalf("list legacy snapshots: %+v (%v)", snaps, err)
	}
	for _, flag := range []string{"-a", "-d"} {
		if err := RunDiskSnapshot(ctx, imageTool, nil, flag, snaps[0].Name, disk); err != nil {
			t.Fatalf("use recovered name with %s: %v", flag, err)
		}
	}
	const next = "更新前 基线"
	if err := RunDiskSnapshot(ctx, imageTool, nil, "-c", next, disk); err != nil {
		t.Fatalf("create a Chinese snapshot: %v", err)
	}
	snaps, err = ListDiskSnapshots(ctx, imageTool, nil, disk)
	if err != nil || len(snaps) != 1 || snaps[0].Name != next {
		t.Fatalf("list new snapshots: %+v (%v)", snaps, err)
	}
}
