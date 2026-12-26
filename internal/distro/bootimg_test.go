package distro

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func buildSyntheticBootImgV4(kernel, ramdisk []byte, cmdline string) []byte {
	const page = 4096
	kPages := (len(kernel) + page - 1) / page
	rPages := (len(ramdisk) + page - 1) / page
	buf := make([]byte, (1+kPages+rPages)*page)

	copy(buf[0:8], AndroidBootMagic)
	binary.LittleEndian.PutUint32(buf[8:12], uint32(len(kernel)))
	binary.LittleEndian.PutUint32(buf[12:16], uint32(len(ramdisk)))
	binary.LittleEndian.PutUint32(buf[16:20], 0x1E00_0000) // os_version
	binary.LittleEndian.PutUint32(buf[20:24], bootImgMinHeaderV4)
	binary.LittleEndian.PutUint32(buf[40:44], 4) // header_version = 4
	copy(buf[44:1580], cmdline)
	binary.LittleEndian.PutUint32(buf[1580:1584], 512) // signature_size

	copy(buf[page:page+len(kernel)], kernel)
	copy(buf[(1+kPages)*page:(1+kPages)*page+len(ramdisk)], ramdisk)
	return buf
}

func buildSyntheticBootImgV2(pageSize int, kernel, ramdisk []byte, cmdline, extra string) []byte {
	kPages := (len(kernel) + pageSize - 1) / pageSize
	rPages := (len(ramdisk) + pageSize - 1) / pageSize
	buf := make([]byte, (1+kPages+rPages)*pageSize)

	copy(buf[0:8], AndroidBootMagic)
	binary.LittleEndian.PutUint32(buf[8:12], uint32(len(kernel)))
	binary.LittleEndian.PutUint32(buf[16:20], uint32(len(ramdisk)))
	binary.LittleEndian.PutUint32(buf[36:40], uint32(pageSize))
	binary.LittleEndian.PutUint32(buf[40:44], 2) // header_version = 2
	copy(buf[64:576], cmdline)
	copy(buf[608:1632], extra)

	copy(buf[pageSize:pageSize+len(kernel)], kernel)
	copy(buf[(1+kPages)*pageSize:(1+kPages)*pageSize+len(ramdisk)], ramdisk)
	return buf
}

func TestAndroidBootImageInspectorV4AndV2Extract(t *testing.T) {
	dir := t.TempDir()
	wantKernel := []byte("FAKE-ANDROID-X86_64-KERNEL-PAYLOAD")
	wantRamdisk := []byte("FAKE-ANDROID-RAMDISK-CPIO-GZ")

	var insp AndroidBootImageInspector

	// v4 GKI boot.img
	v4Path := filepath.Join(dir, "boot-v4.img")
	if err := os.WriteFile(v4Path, buildSyntheticBootImgV4(wantKernel, wantRamdisk, "console=ttyS0 bootconfig"), 0o644); err != nil {
		t.Fatal(err)
	}
	outV4 := filepath.Join(dir, "out-v4")
	kPath, rPath, info, err := insp.ExtractKernelAndRamdisk(v4Path, outV4)
	if err != nil {
		t.Fatalf("ExtractKernelAndRamdisk(v4) failed: %v", err)
	}
	if info.HeaderVersion != 4 || info.PageSize != 4096 || info.SignatureSize != 512 || info.Cmdline != "console=ttyS0 bootconfig" {
		t.Fatalf("unexpected v4 info: %+v", info)
	}
	gotK, _ := os.ReadFile(kPath)
	gotR, _ := os.ReadFile(rPath)
	if !bytes.Equal(gotK, wantKernel) || !bytes.Equal(gotR, wantRamdisk) {
		t.Fatalf("extracted v4 payloads mismatch")
	}

	// v2 legacy boot.img with 2048-byte page size
	v2Path := filepath.Join(dir, "boot-v2.img")
	if err := os.WriteFile(v2Path, buildSyntheticBootImgV2(2048, wantKernel, wantRamdisk, "root=/dev/ram0", "HWC=drm_minigbm"), 0o644); err != nil {
		t.Fatal(err)
	}
	k2, r2, info2, err := insp.ExtractKernelAndRamdisk(v2Path, filepath.Join(dir, "out-v2"))
	if err != nil {
		t.Fatalf("ExtractKernelAndRamdisk(v2) failed: %v", err)
	}
	if info2.HeaderVersion != 2 || info2.PageSize != 2048 || info2.Cmdline != "root=/dev/ram0 HWC=drm_minigbm" {
		t.Fatalf("unexpected v2 info: %+v", info2)
	}
	gotK2, _ := os.ReadFile(k2)
	gotR2, _ := os.ReadFile(r2)
	if !bytes.Equal(gotK2, wantKernel) || !bytes.Equal(gotR2, wantRamdisk) {
		t.Fatalf("extracted v2 payloads mismatch")
	}

	// Reject invalid magic and truncated payload.
	if _, err := insp.Inspect(bytes.NewReader([]byte("NOT-BOOT")), 8); !errors.Is(err, ErrNotAndroidBootImage) {
		t.Fatalf("expected ErrNotAndroidBootImage, got %v", err)
	}
	truncV4 := buildSyntheticBootImgV4(wantKernel, wantRamdisk, "")[:4096]
	if _, err := insp.Inspect(bytes.NewReader(truncV4), int64(len(truncV4))); !errors.Is(err, ErrBootImageUnsupported) {
		t.Fatalf("expected ErrBootImageUnsupported for truncated image, got %v", err)
	}
}
