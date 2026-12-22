package distro

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func buildSyntheticSparse(t *testing.T, blkSz uint32, rawBlock []byte, fillPat [4]byte, dontCareBlocks uint32, withCRC bool) ([]byte, []byte) {
	t.Helper()
	if uint32(len(rawBlock)) != blkSz {
		t.Fatalf("rawBlock len %d != blkSz %d", len(rawBlock), blkSz)
	}
	totalBlocks := uint32(1) + uint32(1) + dontCareBlocks + uint32(1) // RAW + FILL + DONT_CARE + ZERO-FILL
	expected := make([]byte, 0, int(totalBlocks)*int(blkSz))
	expected = append(expected, rawBlock...)
	for i := uint32(0); i < blkSz; i += 4 {
		expected = append(expected, fillPat[:]...)
	}
	expected = append(expected, make([]byte, int(dontCareBlocks+1)*int(blkSz))...)

	var checksum uint32
	totalChunks := uint32(4)
	if withCRC {
		checksum = crc32.ChecksumIEEE(expected)
		totalChunks++
	}

	var buf bytes.Buffer
	var hdr [28]byte
	binary.LittleEndian.PutUint32(hdr[0:4], AndroidSparseMagic)
	binary.LittleEndian.PutUint16(hdr[4:6], 1)
	binary.LittleEndian.PutUint16(hdr[6:8], 0)
	binary.LittleEndian.PutUint16(hdr[8:10], 28)
	binary.LittleEndian.PutUint16(hdr[10:12], 12)
	binary.LittleEndian.PutUint32(hdr[12:16], blkSz)
	binary.LittleEndian.PutUint32(hdr[16:20], totalBlocks)
	binary.LittleEndian.PutUint32(hdr[20:24], totalChunks)
	binary.LittleEndian.PutUint32(hdr[24:28], checksum)
	buf.Write(hdr[:])

	writeChunk := func(typ uint16, blocks uint32, payload []byte) {
		var ch [12]byte
		binary.LittleEndian.PutUint16(ch[0:2], typ)
		binary.LittleEndian.PutUint32(ch[4:8], blocks)
		binary.LittleEndian.PutUint32(ch[8:12], uint32(12+len(payload)))
		buf.Write(ch[:])
		buf.Write(payload)
	}

	writeChunk(chunkTypeRaw, 1, rawBlock)
	writeChunk(chunkTypeFill, 1, fillPat[:])
	writeChunk(chunkTypeDontCare, dontCareBlocks, nil)
	writeChunk(chunkTypeFill, 1, []byte{0, 0, 0, 0})
	if withCRC {
		var c [4]byte
		binary.LittleEndian.PutUint32(c[:], checksum)
		writeChunk(chunkTypeCRC32, 0, c[:])
	}

	return buf.Bytes(), expected
}

func TestAndroidSparseConverterRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	rawBlock := bytes.Repeat([]byte("REIMS-ANDROID-01"), 256) // 4096 bytes
	sparseBytes, wantRaw := buildSyntheticSparse(t, 4096, rawBlock, [4]byte{0xDE, 0xAD, 0xBE, 0xEF}, 4, true)

	src := filepath.Join(dir, "system.simg")
	dst := filepath.Join(dir, "system.raw")
	if err := os.WriteFile(src, sparseBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	var conv AndroidSparseConverter
	isSparse, err := conv.IsSparseFile(src)
	if err != nil || !isSparse {
		t.Fatalf("IsSparseFile = (%v, %v), want (true, nil)", isSparse, err)
	}

	res, err := conv.ConvertToRaw(context.Background(), src, dst)
	if err != nil {
		t.Fatalf("ConvertToRaw failed: %v", err)
	}
	if res.Header.VirtualSize != uint64(len(wantRaw)) || res.RawChunks != 1 || res.FillChunks != 2 || res.DontCareChunks != 1 {
		t.Fatalf("unexpected conversion summary: %+v", res)
	}

	gotRaw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRaw, wantRaw) {
		t.Fatalf("converted raw image bytes differ (len got=%d want=%d)", len(gotRaw), len(wantRaw))
	}

	// Corrupt CRC32 checksum -> must fail with ErrSparseChecksum.
	badCRC := append([]byte(nil), sparseBytes...)
	badCRC[len(badCRC)-1] ^= 0xFF
	badPath := filepath.Join(dir, "bad-crc.simg")
	if err := os.WriteFile(badPath, badCRC, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := conv.ConvertToRaw(context.Background(), badPath, filepath.Join(dir, "bad.raw")); !errors.Is(err, ErrSparseChecksum) {
		t.Fatalf("expected ErrSparseChecksum, got %v", err)
	}

	// Non-sparse file -> IsSparseFile returns false and ConvertToRaw returns ErrNotAndroidSparse.
	notSparse := filepath.Join(dir, "plain.raw")
	if err := os.WriteFile(notSparse, []byte("not-a-sparse-image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := conv.IsSparseFile(notSparse); err != nil || ok {
		t.Fatalf("IsSparseFile(plain) = (%v, %v), want (false, nil)", ok, err)
	}
	if _, err := conv.ConvertToRaw(context.Background(), notSparse, filepath.Join(dir, "out.raw")); !errors.Is(err, ErrNotAndroidSparse) {
		t.Fatalf("expected ErrNotAndroidSparse, got %v", err)
	}
}

func TestAndroidSparseRejectsTruncatedRawChunkWithAndWithoutCRC(t *testing.T) {
	const blockSize = 4096
	for _, tc := range []struct {
		name     string
		checksum uint32
	}{
		{name: "without_crc", checksum: 0},
		{name: "with_crc", checksum: 0x12345678},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			_ = binary.Write(&buf, binary.LittleEndian, AndroidSparseMagic)
			_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
			_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
			_ = binary.Write(&buf, binary.LittleEndian, uint16(28))
			_ = binary.Write(&buf, binary.LittleEndian, uint16(12))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(blockSize))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
			_ = binary.Write(&buf, binary.LittleEndian, tc.checksum)

			// Declare a 1-block RAW chunk (4096 bytes), but write only 100 bytes.
			_ = binary.Write(&buf, binary.LittleEndian, chunkTypeRaw)
			_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(12+blockSize))
			buf.Write(bytes.Repeat([]byte{0xEE}, 100))

			dir := t.TempDir()
			src := filepath.Join(dir, "truncated.simg")
			if err := os.WriteFile(src, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			var conv AndroidSparseConverter
			if _, err := conv.ConvertToRaw(context.Background(), src, filepath.Join(dir, "out.raw")); !errors.Is(err, ErrSparseInvalidChunk) {
				t.Fatalf("expected ErrSparseInvalidChunk on truncated RAW chunk, got %v", err)
			}
		})
	}
}
