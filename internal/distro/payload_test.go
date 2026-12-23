package distro

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// Minimal protobuf encoders for building synthetic CrAU v2 payloads in unit tests.
func pbAppendTag(dst []byte, field uint64, wire uint8) []byte {
	return binary.AppendUvarint(dst, (field<<3)|uint64(wire))
}

func pbAppendVarint(dst []byte, field uint64, v uint64) []byte {
	dst = pbAppendTag(dst, field, 0)
	return binary.AppendUvarint(dst, v)
}

func pbAppendBytes(dst []byte, field uint64, data []byte) []byte {
	dst = pbAppendTag(dst, field, 2)
	dst = binary.AppendUvarint(dst, uint64(len(data)))
	return append(dst, data...)
}

func pbEncodeExtent(startBlock, numBlocks uint64) []byte {
	var b []byte
	b = pbAppendVarint(b, 1, startBlock)
	b = pbAppendVarint(b, 2, numBlocks)
	return b
}

func pbEncodeOp(opType AndroidPayloadOpType, dataOff, dataLen uint64, extents [][2]uint64, hash []byte) []byte {
	var b []byte
	b = pbAppendVarint(b, 1, uint64(opType))
	if dataLen > 0 || dataOff > 0 {
		b = pbAppendVarint(b, 2, dataOff)
		b = pbAppendVarint(b, 3, dataLen)
	}
	for _, e := range extents {
		// Per AOSP update_metadata.proto: dst_extents is field 6 (src_extents is field 4).
		b = pbAppendBytes(b, 6, pbEncodeExtent(e[0], e[1]))
	}
	if len(hash) > 0 {
		b = pbAppendBytes(b, 8, hash)
	}
	return b
}

func pbEncodePartitionInfo(size uint64, hash []byte) []byte {
	var b []byte
	b = pbAppendVarint(b, 1, size)
	if len(hash) > 0 {
		b = pbAppendBytes(b, 2, hash)
	}
	return b
}

func pbBuildCrAUv2(manifest, metaSig, blobs []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(AndroidPayloadMagic)
	_ = binary.Write(&buf, binary.BigEndian, AndroidPayloadVersionV2)
	_ = binary.Write(&buf, binary.BigEndian, uint64(len(manifest)))
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(metaSig)))
	buf.Write(manifest)
	buf.Write(metaSig)
	buf.Write(blobs)
	return buf.Bytes()
}

func xzCompress(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatalf("xz.NewWriter: %v", err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatalf("xz write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("xz close: %v", err)
	}
	return buf.Bytes()
}

func zstdCompress(t *testing.T, data []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	defer enc.Close()
	return enc.EncodeAll(data, nil)
}

func TestAndroidPayloadInspectAndExtractAllEncodings(t *testing.T) {
	const blockSize = 4096

	// Construct a 4-block synthetic partition:
	//   block 0: REPLACE (raw)
	//   block 1: ZERO (sparse hole)
	//   block 2: REPLACE_XZ
	//   block 3: ZSTD
	blk0 := bytes.Repeat([]byte{0xA1}, blockSize)
	blk1 := make([]byte, blockSize)
	blk2 := bytes.Repeat([]byte{0xB2}, blockSize)
	blk3 := bytes.Repeat([]byte{0xC3}, blockSize)

	expectedPartition := append(append(append(append([]byte(nil), blk0...), blk1...), blk2...), blk3...)
	partSum := sha256.Sum256(expectedPartition)

	xzBlob := xzCompress(t, blk2)
	zstdBlob := zstdCompress(t, blk3)

	var blobs bytes.Buffer
	off0 := uint64(blobs.Len())
	blobs.Write(blk0)
	h0 := sha256.Sum256(blk0)

	off2 := uint64(blobs.Len())
	blobs.Write(xzBlob)
	h2 := sha256.Sum256(xzBlob)

	off3 := uint64(blobs.Len())
	blobs.Write(zstdBlob)
	h3 := sha256.Sum256(zstdBlob)

	var partMsg []byte
	partMsg = pbAppendBytes(partMsg, 1, []byte("boot"))
	partMsg = pbAppendBytes(partMsg, 7, pbEncodePartitionInfo(uint64(len(expectedPartition)), partSum[:]))
	partMsg = pbAppendBytes(partMsg, 8, pbEncodeOp(PayloadOpReplace, off0, uint64(len(blk0)), [][2]uint64{{0, 1}}, h0[:]))
	partMsg = pbAppendBytes(partMsg, 8, pbEncodeOp(PayloadOpZero, 0, 0, [][2]uint64{{1, 1}}, nil))
	partMsg = pbAppendBytes(partMsg, 8, pbEncodeOp(PayloadOpReplaceXZ, off2, uint64(len(xzBlob)), [][2]uint64{{2, 1}}, h2[:]))
	partMsg = pbAppendBytes(partMsg, 8, pbEncodeOp(PayloadOpReplaceZSTD, off3, uint64(len(zstdBlob)), [][2]uint64{{3, 1}}, h3[:]))

	var manifest []byte
	manifest = pbAppendVarint(manifest, 3, blockSize)
	manifest = pbAppendVarint(manifest, 12, 0)
	manifest = pbAppendBytes(manifest, 13, partMsg)
	manifest = pbAppendBytes(manifest, 18, []byte("2026-12-05"))

	payloadBytes := pbBuildCrAUv2(manifest, []byte("fake-sig-bytes"), blobs.Bytes())

	tmpDir := t.TempDir()

	var extractor AndroidPayloadExtractor

	// 1. Test standalone payload.bin
	binPath := filepath.Join(tmpDir, "payload.bin")
	if err := os.WriteFile(binPath, payloadBytes, 0o600); err != nil {
		t.Fatalf("write payload.bin: %v", err)
	}
	r, err := extractor.Open(binPath)
	if err != nil {
		t.Fatalf("Open(bin): %v", err)
	}
	defer r.Close()

	m := r.Manifest()
	if !m.IsFullPayload || m.BlockSize != blockSize || m.SecurityPatchLevel != "2026-12-05" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if len(m.Partitions) != 1 || m.Partitions[0].Name != "boot" {
		t.Fatalf("unexpected partitions: %+v", m.Partitions)
	}

	outImg := filepath.Join(tmpDir, "boot.img")
	res, err := r.ExtractPartition(context.Background(), "boot", outImg)
	if err != nil {
		t.Fatalf("ExtractPartition: %v", err)
	}
	if !res.SHA256Verified || res.Size != uint64(len(expectedPartition)) {
		t.Fatalf("unexpected extract result: %+v", res)
	}
	gotBytes, err := os.ReadFile(outImg)
	if err != nil {
		t.Fatalf("read extracted boot.img: %v", err)
	}
	if !bytes.Equal(gotBytes, expectedPartition) {
		t.Fatalf("extracted bytes mismatch")
	}

	// 2. Test OTA update.zip with STORED payload.bin (standard Android A/B OTA zip layout)
	zipPath := filepath.Join(tmpDir, "update.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)
	hdr := &zip.FileHeader{Name: "payload.bin", Method: zip.Store}
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("create zip header: %v", err)
	}
	if _, err := w.Write(payloadBytes); err != nil {
		t.Fatalf("write zip entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	_ = zf.Close()

	zr, err := extractor.Open(zipPath)
	if err != nil {
		t.Fatalf("Open(zip): %v", err)
	}
	defer zr.Close()

	outZipImg := filepath.Join(tmpDir, "boot_from_zip.img")
	zres, err := zr.ExtractPartition(context.Background(), "boot", outZipImg)
	if err != nil {
		t.Fatalf("ExtractPartition(zip): %v", err)
	}
	if !zres.SHA256Verified || zres.SHA256Hex != res.SHA256Hex {
		t.Fatalf("zip extract hash mismatch: %+v vs %+v", zres, res)
	}
}

func TestAndroidPayloadRejectsEncryptedAndIncremental(t *testing.T) {
	tmpDir := t.TempDir()

	var extractor AndroidPayloadExtractor
	// 1. Encrypted OEM .ozip magic
	ozip := filepath.Join(tmpDir, "test.ozip")
	if err := os.WriteFile(ozip, []byte("OPPOENCRYPT!0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := extractor.Open(ozip); !errors.Is(err, ErrPayloadEncryptedOEM) {
		t.Fatalf("expected ErrPayloadEncryptedOEM, got %v", err)
	}

	// 2. Incremental OTA with SOURCE_COPY op
	var partMsg []byte
	partMsg = pbAppendBytes(partMsg, 1, []byte("system"))
	partMsg = pbAppendBytes(partMsg, 7, pbEncodePartitionInfo(4096, nil))
	partMsg = pbAppendBytes(partMsg, 8, pbEncodeOp(PayloadOpSourceCopy, 0, 0, [][2]uint64{{0, 1}}, nil))
	var manifest []byte
	manifest = pbAppendVarint(manifest, 3, 4096)
	manifest = pbAppendVarint(manifest, 12, 6)
	manifest = pbAppendBytes(manifest, 13, partMsg)

	incPath := filepath.Join(tmpDir, "delta.bin")
	if err := os.WriteFile(incPath, pbBuildCrAUv2(manifest, nil, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := extractor.Open(incPath)
	if err != nil {
		t.Fatalf("Open(delta): %v", err)
	}
	defer r.Close()
	if r.Manifest().IsFullPayload {
		t.Fatalf("expected IsFullPayload=false for delta")
	}
	if _, err := r.ExtractPartition(context.Background(), "system", filepath.Join(tmpDir, "system.img")); !errors.Is(err, ErrPayloadIncremental) {
		t.Fatalf("expected ErrPayloadIncremental, got %v", err)
	}
}

func TestAndroidPayloadWireFieldMappingAndBounds(t *testing.T) {
	const blockSize = 4096
	tmpDir := t.TempDir()
	var extractor AndroidPayloadExtractor

	// 1. Independently encoded AOSP InstallOperation using raw wire tags:
	//    field 1 (type=0 REPLACE): 0x08 0x00
	//    field 2 (data_offset=0):  0x10 0x00
	//    field 3 (data_length=4096): 0x18 0x80 0x20
	//    field 6 (dst_extents={start_block:0, num_blocks:1}): tag 0x32 len 0x04 {0x08 0x00 0x10 0x01}
	blk := bytes.Repeat([]byte{0x5A}, blockSize)
	sum := sha256.Sum256(blk)
	rawOp := []byte{
		0x08, 0x00,
		0x10, 0x00,
		0x18, 0x80, 0x20,
		0x32, 0x04, 0x08, 0x00, 0x10, 0x01,
	}
	var partMsg []byte
	partMsg = pbAppendBytes(partMsg, 1, []byte("boot"))
	partMsg = pbAppendBytes(partMsg, 7, pbEncodePartitionInfo(blockSize, sum[:]))
	partMsg = pbAppendBytes(partMsg, 8, rawOp)
	var manifest []byte
	manifest = pbAppendVarint(manifest, 3, blockSize)
	manifest = pbAppendBytes(manifest, 13, partMsg)

	pPath := filepath.Join(tmpDir, "wire.bin")
	if err := os.WriteFile(pPath, pbBuildCrAUv2(manifest, nil, blk), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := extractor.Open(pPath)
	if err != nil {
		t.Fatalf("Open(wire): %v", err)
	}
	outPath := filepath.Join(tmpDir, "wire_boot.img")
	res, err := r.ExtractPartition(context.Background(), "boot", outPath)
	_ = r.Close()
	if err != nil {
		t.Fatalf("ExtractPartition(wire): %v", err)
	}
	if !res.SHA256Verified {
		t.Fatalf("expected SHA256Verified=true")
	}

	// 2. Field 4 (src_extents) must be treated as incremental source dependency, NOT dst_extents.
	srcOp := []byte{
		0x08, 0x00, // REPLACE
		0x22, 0x04, 0x08, 0x00, 0x10, 0x01, // field 4 = src_extents
	}
	var srcPart []byte
	srcPart = pbAppendBytes(srcPart, 1, []byte("boot"))
	srcPart = pbAppendBytes(srcPart, 7, pbEncodePartitionInfo(blockSize, nil))
	srcPart = pbAppendBytes(srcPart, 8, srcOp)
	var srcManifest []byte
	srcManifest = pbAppendVarint(srcManifest, 3, blockSize)
	srcManifest = pbAppendBytes(srcManifest, 13, srcPart)
	srcPath := filepath.Join(tmpDir, "src_ext.bin")
	if err := os.WriteFile(srcPath, pbBuildCrAUv2(srcManifest, nil, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	sr, err := extractor.Open(srcPath)
	if err != nil {
		t.Fatalf("Open(src_ext): %v", err)
	}
	defer sr.Close()
	if sr.Manifest().IsFullPayload {
		t.Fatalf("expected IsFullPayload=false when op has src_extents (field 4)")
	}
	if _, err := sr.ExtractPartition(context.Background(), "boot", filepath.Join(tmpDir, "src_boot.img")); !errors.Is(err, ErrPayloadIncremental) {
		t.Fatalf("expected ErrPayloadIncremental for src_extents, got %v", err)
	}

	// 3. Extent overflow / out-of-bounds ZERO must be rejected before writing.
	var badPart []byte
	badPart = pbAppendBytes(badPart, 1, []byte("boot"))
	badPart = pbAppendBytes(badPart, 7, pbEncodePartitionInfo(blockSize, nil))
	badPart = pbAppendBytes(badPart, 8, pbEncodeOp(PayloadOpZero, 0, 0, [][2]uint64{{^uint64(0) - 1, 4}}, nil))
	var badManifest []byte
	badManifest = pbAppendVarint(badManifest, 3, blockSize)
	badManifest = pbAppendBytes(badManifest, 13, badPart)
	badPath := filepath.Join(tmpDir, "overflow.bin")
	if err := os.WriteFile(badPath, pbBuildCrAUv2(badManifest, nil, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	br, err := extractor.Open(badPath)
	if err != nil {
		t.Fatalf("Open(overflow): %v", err)
	}
	defer br.Close()
	if _, err := br.ExtractPartition(context.Background(), "boot", filepath.Join(tmpDir, "overflow.img")); !errors.Is(err, ErrPayloadInvalidManifest) {
		t.Fatalf("expected ErrPayloadInvalidManifest on extent overflow, got %v", err)
	}

	// 4. Truncated stream when partition hash is empty must fail rather than silently committing.
	shortBlob := zstdCompress(t, bytes.Repeat([]byte{0x77}, 128))
	var truncPart []byte
	truncPart = pbAppendBytes(truncPart, 1, []byte("boot"))
	truncPart = pbAppendBytes(truncPart, 7, pbEncodePartitionInfo(blockSize, nil))
	truncPart = pbAppendBytes(truncPart, 8, pbEncodeOp(PayloadOpReplaceZSTD, 0, uint64(len(shortBlob)), [][2]uint64{{0, 1}}, nil))
	var truncManifest []byte
	truncManifest = pbAppendVarint(truncManifest, 3, blockSize)
	truncManifest = pbAppendBytes(truncManifest, 13, truncPart)
	truncPath := filepath.Join(tmpDir, "truncated.bin")
	if err := os.WriteFile(truncPath, pbBuildCrAUv2(truncManifest, nil, shortBlob), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := extractor.Open(truncPath)
	if err != nil {
		t.Fatalf("Open(truncated): %v", err)
	}
	defer tr.Close()
	if _, err := tr.ExtractPartition(context.Background(), "boot", filepath.Join(tmpDir, "truncated.img")); err == nil {
		t.Fatalf("expected error on truncated operation stream without partition hash")
	}
}
