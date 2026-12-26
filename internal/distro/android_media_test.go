package distro

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAndroidMediaInspectorAllFormats(t *testing.T) {
	tmpDir := t.TempDir()
	var inspector AndroidMediaInspector

	// 1. Bootable ISO-9660 (Bliss OS style)
	isoBuf := make([]byte, 0x9000)
	isoBuf[0x8000] = 0x01
	copy(isoBuf[0x8001:0x8006], "CD001")
	copy(isoBuf[0x8028:0x8048], "BLISS_OS_16_X86_64              ")
	isoPath := filepath.Join(tmpDir, "bliss.iso")
	if err := os.WriteFile(isoPath, isoBuf, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := inspector.Inspect(isoPath)
	if err != nil {
		t.Fatalf("Inspect(iso): %v", err)
	}
	if rep.Format != AndroidMediaISO || !rep.Supported || rep.RecommendedRoute != AndroidRouteX86ISO || rep.VolumeID != "BLISS_OS_16_X86_64" {
		t.Fatalf("unexpected ISO report: %+v", rep)
	}

	// 2. Android boot.img v4
	bootBuf := make([]byte, 4096*2)
	copy(bootBuf[0:8], AndroidBootMagic)
	binary.LittleEndian.PutUint32(bootBuf[8:12], 512)
	binary.LittleEndian.PutUint32(bootBuf[12:16], 0)
	binary.LittleEndian.PutUint32(bootBuf[20:24], 1584)
	binary.LittleEndian.PutUint32(bootBuf[40:44], 4)
	copy(bootBuf[44:], "console=ttyS0 androidboot.hardware=reims")
	bootPath := filepath.Join(tmpDir, "boot.img")
	if err := os.WriteFile(bootPath, bootBuf, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = inspector.Inspect(bootPath)
	if err != nil {
		t.Fatalf("Inspect(boot.img): %v", err)
	}
	if rep.Format != AndroidMediaBootImg || !rep.Supported || rep.BootImage == nil || rep.BootImage.HeaderVersion != 4 {
		t.Fatalf("unexpected boot.img report: %+v", rep)
	}

	// 3. Android Sparse image
	sparseBuf := make([]byte, 28)
	binary.LittleEndian.PutUint32(sparseBuf[0:4], AndroidSparseMagic)
	binary.LittleEndian.PutUint16(sparseBuf[4:6], 1)
	binary.LittleEndian.PutUint16(sparseBuf[8:10], 28)
	binary.LittleEndian.PutUint16(sparseBuf[10:12], 12)
	binary.LittleEndian.PutUint32(sparseBuf[12:16], 4096)
	binary.LittleEndian.PutUint32(sparseBuf[16:20], 4)
	binary.LittleEndian.PutUint32(sparseBuf[20:24], 1)
	sparsePath := filepath.Join(tmpDir, "system.img")
	if err := os.WriteFile(sparsePath, sparseBuf, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = inspector.Inspect(sparsePath)
	if err != nil {
		t.Fatalf("Inspect(sparse): %v", err)
	}
	if rep.Format != AndroidMediaSparseImg || !rep.Supported || !rep.NeedsExtraction || rep.SparseHeader == nil || rep.SparseHeader.VirtualSize != 16384 {
		t.Fatalf("unexpected sparse report: %+v", rep)
	}

	// 4. Raw EROFS partition image
	erofsBuf := make([]byte, 4096)
	binary.LittleEndian.PutUint32(erofsBuf[1024:1028], 0xE0F5E1E2)
	erofsPath := filepath.Join(tmpDir, "vendor.img")
	if err := os.WriteFile(erofsPath, erofsBuf, 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = inspector.Inspect(erofsPath)
	if err != nil {
		t.Fatalf("Inspect(erofs): %v", err)
	}
	if rep.Format != AndroidMediaRawImg || !rep.Supported || rep.Filesystem != "erofs" {
		t.Fatalf("unexpected erofs report: %+v", rep)
	}

	// 5. Encrypted OEM .ozip
	ozipPath := filepath.Join(tmpDir, "coloros.ozip")
	if err := os.WriteFile(ozipPath, []byte("OPPOENCRYPT!deadbeef"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err = inspector.Inspect(ozipPath)
	if err != nil {
		t.Fatalf("Inspect(ozip): %v", err)
	}
	if rep.Format != AndroidMediaEncryptedOEM || rep.Supported {
		t.Fatalf("unexpected ozip report: %+v", rep)
	}

	// 6. Full OTA update.zip with STORED payload.bin
	blk := bytes.Repeat([]byte{0x5A}, 4096)
	sum := sha256.Sum256(blk)
	var partMsg []byte
	partMsg = pbAppendBytes(partMsg, 1, []byte("system"))
	partMsg = pbAppendBytes(partMsg, 7, pbEncodePartitionInfo(4096, sum[:]))
	partMsg = pbAppendBytes(partMsg, 8, pbEncodeOp(PayloadOpReplace, 0, 4096, [][2]uint64{{0, 1}}, sum[:]))
	var manifest []byte
	manifest = pbAppendVarint(manifest, 3, 4096)
	manifest = pbAppendBytes(manifest, 13, partMsg)
	payloadBytes := pbBuildCrAUv2(manifest, nil, blk)

	zipPath := filepath.Join(tmpDir, "flyme_update.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "payload.bin", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(payloadBytes)
	_ = zw.Close()
	_ = zf.Close()

	rep, err = inspector.Inspect(zipPath)
	if err != nil {
		t.Fatalf("Inspect(ota zip): %v", err)
	}
	if rep.Format != AndroidMediaOTAZip || !rep.Supported || !rep.IsFullPayload || len(rep.Partitions) != 1 || rep.Partitions[0].Name != "system" {
		t.Fatalf("unexpected OTA zip report: %+v", rep)
	}

	// 7. Official Fastboot .tgz (Xiaomi HyperOS style)
	tgzPath := filepath.Join(tmpDir, "hyperos_fastboot.tgz")
	tf, err := os.Create(tgzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(tf)
	tw := tar.NewWriter(gw)
	for _, entry := range []struct {
		name string
		body string
	}{
		{"rom/flash_all.sh", "#!/bin/sh\n"},
		{"rom/images/boot.img", "dummyboot"},
		{"rom/images/super.img", "dummysuper"},
	} {
		_ = tw.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o644, Size: int64(len(entry.body))})
		_, _ = tw.Write([]byte(entry.body))
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = tf.Close()

	rep, err = inspector.Inspect(tgzPath)
	if err != nil {
		t.Fatalf("Inspect(fastboot tgz): %v", err)
	}
	if rep.Format != AndroidMediaFastbootTGZ || !rep.Supported || len(rep.Partitions) != 2 {
		t.Fatalf("unexpected fastboot tgz report: %+v", rep)
	}
}

func TestOfficialAndroidPortalsAreHTTPS(t *testing.T) {
	var inspector AndroidMediaInspector
	portals := inspector.OfficialPortals()
	if len(portals) < 5 {
		t.Fatalf("expected at least 5 official portals, got %d", len(portals))
	}
	for _, p := range portals {
		if !strings.HasPrefix(p.OfficialURL, "https://") {
			t.Errorf("portal %s URL %q must be HTTPS", p.ID, p.OfficialURL)
		}
		if p.ID == "" || p.Name == "" || p.Arch == "" {
			t.Errorf("portal %+v missing required metadata", p)
		}
	}
}
