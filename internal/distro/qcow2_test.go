package distro

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type qcow2Builder struct {
	version         uint32
	clusterBits     uint32
	virtualSize     uint64
	backingOffset   uint64
	backingSize     uint32
	cryptMethod     uint32
	incompat        uint64
	headerLen       uint32
	compressionType uint8
	writeCompByte   bool
}

func defaultV3Builder(clusterBits uint32, virtualSize uint64) qcow2Builder {
	return qcow2Builder{
		version:       3,
		clusterBits:   clusterBits,
		virtualSize:   virtualSize,
		headerLen:     105,
		writeCompByte: true,
	}
}

func (b qcow2Builder) writeHeader(buf []byte, l1Size uint32, l1Offset uint64) {
	binary.BigEndian.PutUint32(buf[0:4], qcow2Magic)
	binary.BigEndian.PutUint32(buf[4:8], b.version)
	binary.BigEndian.PutUint64(buf[8:16], b.backingOffset)
	binary.BigEndian.PutUint32(buf[16:20], b.backingSize)
	binary.BigEndian.PutUint32(buf[20:24], b.clusterBits)
	binary.BigEndian.PutUint64(buf[24:32], b.virtualSize)
	binary.BigEndian.PutUint32(buf[32:36], b.cryptMethod)
	binary.BigEndian.PutUint32(buf[36:40], l1Size)
	binary.BigEndian.PutUint64(buf[40:48], l1Offset)
	if b.version == 3 {
		binary.BigEndian.PutUint64(buf[72:80], b.incompat)
		binary.BigEndian.PutUint32(buf[96:100], 4) // refcount_order = 4 (16-bit)
		binary.BigEndian.PutUint32(buf[100:104], b.headerLen)
		if b.writeCompByte {
			buf[104] = b.compressionType
		}
	}
}

func compressRawFlate(t *testing.T, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := flate.NewWriter(&out, flate.DefaultCompression)
	if err != nil {
		t.Fatalf("flate.NewWriter: %v", err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatalf("flate write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("flate close: %v", err)
	}
	return out.Bytes()
}

func encodeCompressedL2Entry(clusterBits uint32, coffset uint64, compressedLen uint64) uint64 {
	x := 62 - (clusterBits - 8)
	startSector := coffset / 512
	endSector := (coffset + compressedLen - 1) / 512
	additionalSectors := endSector - startSector
	return qcow2L2Compressed | (additionalSectors << x) | coffset
}

func TestConvertQCOW2V3MixedClusters(t *testing.T) {
	// cluster_bits = 12 (4096 bytes), 512 L2 entries per table.
	// Virtual size = 6 clusters + 1024 bytes (partial trailing cluster, multiple of 512).
	const (
		clusterBits = 12
		clusterSize = 1 << clusterBits // 4096
		virtualSize = 6*clusterSize + 1024
	)

	// Layout:
	// cluster 0: header (with dirty bit set, which must be allowed for read-only)
	// cluster 1: L1 table (1 entry -> cluster 2)
	// cluster 2: L2 table
	// cluster 3: standard uncompressed cluster for guest cluster 0
	// cluster 4: compressed data region containing two compressed clusters:
	//            - guest cluster 2 at offset 4*clusterSize + 73 (non-sector-aligned!)
	//            - guest cluster 6 (partial tail) at next non-aligned offset
	// cluster 5: standard uncompressed cluster for guest cluster 4 (marked all-zeroes bit 0 -> must read as zero!)
	// guest cluster 1: unallocated (L2 = 0) -> sparse zeroes
	// guest cluster 3: allocated standard cluster containing all zeroes -> skipped sparse
	// guest cluster 5: unallocated (L2 = 0) -> sparse zeroes

	pattern0 := bytes.Repeat([]byte("UNCOMPRESSED-0!"), clusterSize/15+1)[:clusterSize]
	pattern2 := bytes.Repeat([]byte("DEFLATE-CLUSTER-2-PAYLOAD-"), clusterSize/26+1)[:clusterSize]
	pattern6 := make([]byte, clusterSize)
	copy(pattern6, bytes.Repeat([]byte("TAIL-1024-BYTES!"), 1024/16))

	comp2 := compressRawFlate(t, pattern2)
	comp6 := compressRawFlate(t, pattern6)

	img := make([]byte, 7*clusterSize)

	hdr := defaultV3Builder(clusterBits, virtualSize)
	hdr.incompat = qcow2IncompatDirtyBit
	hdr.writeHeader(img, 1, 1*clusterSize)

	// L1[0] -> cluster 2 (with refcount==1 bit 63 set)
	binary.BigEndian.PutUint64(img[1*clusterSize:], (1<<63)|(2*clusterSize))

	l2Base := 2 * clusterSize
	// L2[0] -> standard cluster 3
	binary.BigEndian.PutUint64(img[l2Base+0*8:], (1<<63)|(3*clusterSize))
	copy(img[3*clusterSize:], pattern0)

	// L2[1] -> 0 (unallocated sparse)

	// L2[2] -> compressed inside cluster 4 at unaligned byte offset +73
	comp2Off := uint64(4*clusterSize + 73)
	copy(img[comp2Off:], comp2)
	binary.BigEndian.PutUint64(img[l2Base+2*8:], encodeCompressedL2Entry(clusterBits, comp2Off, uint64(len(comp2))))

	// L2[3] -> standard cluster 6 containing all zeroes
	binary.BigEndian.PutUint64(img[l2Base+3*8:], (1<<63)|(6*clusterSize))

	// L2[4] -> v3 all-zeroes bit set even though host offset points to non-zero cluster 5!
	copy(img[5*clusterSize:], bytes.Repeat([]byte{0xAA}, clusterSize))
	binary.BigEndian.PutUint64(img[l2Base+4*8:], (1<<63)|(5*clusterSize)|qcow2L2AllZeroesBit)

	// L2[5] -> 0 (unallocated sparse)

	// L2[6] -> compressed partial trailing cluster at offset comp2Off + len(comp2) + 19
	comp6Off := comp2Off + uint64(len(comp2)) + 19
	copy(img[comp6Off:], comp6)
	binary.BigEndian.PutUint64(img[l2Base+6*8:], encodeCompressedL2Entry(clusterBits, comp6Off, uint64(len(comp6))))

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "test.qcow2")
	dstPath := filepath.Join(dir, "out.raw")
	if err := os.WriteFile(srcPath, img, 0o644); err != nil {
		t.Fatal(err)
	}

	isQ, err := IsQCOW2File(srcPath)
	if err != nil || !isQ {
		t.Fatalf("IsQCOW2File = (%v, %v), want (true, nil)", isQ, err)
	}

	var lastDone, lastTotal int64
	gotHdr, err := ConvertQCOW2ToRaw(context.Background(), srcPath, dstPath, func(done, total int64) {
		lastDone, lastTotal = done, total
	})
	if err != nil {
		t.Fatalf("ConvertQCOW2ToRaw: %v", err)
	}
	if gotHdr.Version != 3 || gotHdr.VirtualSize != virtualSize || gotHdr.ClusterSize != clusterSize {
		t.Fatalf("unexpected header: %+v", gotHdr)
	}
	if lastDone != virtualSize || lastTotal != virtualSize {
		t.Fatalf("progress = (%d, %d), want (%d, %d)", lastDone, lastTotal, virtualSize, virtualSize)
	}

	raw, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != virtualSize {
		t.Fatalf("raw size = %d, want %d", len(raw), virtualSize)
	}

	want := make([]byte, virtualSize)
	copy(want[0*clusterSize:], pattern0)
	copy(want[2*clusterSize:], pattern2)
	copy(want[6*clusterSize:], pattern6[:1024])

	if !bytes.Equal(raw, want) {
		for i := range want {
			if raw[i] != want[i] {
				t.Fatalf("raw output mismatch at byte 0x%x: got 0x%02x, want 0x%02x", i, raw[i], want[i])
			}
		}
	}
}

func TestConvertQCOW2SparseMultiGigabyteIsFast(t *testing.T) {
	// 2 GiB virtual disk with only 1 allocated cluster at offset 0 and an
	// unallocated L1 tail: sparse Truncate + skip must complete in milliseconds.
	const (
		clusterBits = 16 // 64 KiB
		clusterSize = 1 << clusterBits
		virtualSize = 2 << 30 // 2 GiB
	)
	img := make([]byte, 4*clusterSize)
	hdr := defaultV3Builder(clusterBits, virtualSize)
	hdr.writeHeader(img, 4, 1*clusterSize)
	binary.BigEndian.PutUint64(img[1*clusterSize:], (1<<63)|(2*clusterSize))
	binary.BigEndian.PutUint64(img[2*clusterSize:], (1<<63)|(3*clusterSize))
	copy(img[3*clusterSize:], []byte("SPARSE-GPT-HEADER"))

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "sparse.qcow2")
	dstPath := filepath.Join(dir, "sparse.raw")
	if err := os.WriteFile(srcPath, img, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := ConvertQCOW2ToRaw(context.Background(), srcPath, dstPath, nil); err != nil {
		t.Fatalf("ConvertQCOW2ToRaw(2GiB sparse): %v", err)
	}
	info, err := os.Stat(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != virtualSize {
		t.Fatalf("sparse raw size = %d, want %d", info.Size(), virtualSize)
	}
	f, err := os.Open(dstPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 17)
	if _, err := f.ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "SPARSE-GPT-HEADER" {
		t.Fatalf("head = %q, want SPARSE-GPT-HEADER", string(buf))
	}
}

func TestConvertQCOW2RejectsUndersizedL1Table(t *testing.T) {
	const (
		clusterBits = 16
		clusterSize = 1 << clusterBits
		virtualSize = 2 << 30 // needs 4 L1 entries
	)
	img := make([]byte, 2*clusterSize)
	hdr := defaultV3Builder(clusterBits, virtualSize)
	hdr.writeHeader(img, 1, 1*clusterSize) // undersized: 1 < 4
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "undersized.qcow2")
	if err := os.WriteFile(srcPath, img, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConvertQCOW2ToRaw(context.Background(), srcPath, filepath.Join(dir, "out.raw"), nil); !errors.Is(err, ErrQCOW2Corrupt) {
		t.Fatalf("expected ErrQCOW2Corrupt for undersized L1 table, got %v", err)
	}
}

func TestConvertQCOW2V2Supported(t *testing.T) {
	const (
		clusterBits = 12
		clusterSize = 1 << clusterBits
		virtualSize = 2 * clusterSize
	)
	img := make([]byte, 4*clusterSize)
	b := qcow2Builder{version: 2, clusterBits: clusterBits, virtualSize: virtualSize}
	b.writeHeader(img, 1, 1*clusterSize)
	binary.BigEndian.PutUint64(img[1*clusterSize:], 2*clusterSize)
	binary.BigEndian.PutUint64(img[2*clusterSize+8:], 3*clusterSize)
	copy(img[3*clusterSize:], []byte("V2-CLUSTER-1"))

	dir := t.TempDir()
	src := filepath.Join(dir, "v2.qcow2")
	dst := filepath.Join(dir, "v2.raw")
	if err := os.WriteFile(src, img, 0o644); err != nil {
		t.Fatal(err)
	}
	hdr, err := ConvertQCOW2ToRaw(context.Background(), src, dst, nil)
	if err != nil {
		t.Fatalf("ConvertQCOW2ToRaw(v2): %v", err)
	}
	if hdr.Version != 2 {
		t.Fatalf("version = %d, want 2", hdr.Version)
	}
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw[clusterSize:clusterSize+12]) != "V2-CLUSTER-1" {
		t.Fatalf("unexpected v2 cluster 1 payload")
	}
}

func TestQCOW2RejectsUnsafeAndInvalidHeaders(t *testing.T) {
	const clusterBits = 12
	const clusterSize = 1 << clusterBits

	makeImg := func(mutate func(*qcow2Builder, []byte)) []byte {
		buf := make([]byte, 2*clusterSize)
		b := defaultV3Builder(clusterBits, 4*clusterSize)
		if mutate != nil {
			mutate(&b, buf)
		}
		b.writeHeader(buf, 0, 0)
		return buf
	}

	cases := []struct {
		name    string
		build   func() []byte
		wantErr error
	}{
		{
			name: "invalid_magic",
			build: func() []byte {
				buf := makeImg(nil)
				copy(buf[0:4], "NOPE")
				return buf
			},
			wantErr: ErrQCOW2InvalidMagic,
		},
		{
			name: "unsupported_version",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.version = 4 })
			},
			wantErr: ErrQCOW2UnsupportedVersion,
		},
		{
			name: "backing_file_rejected",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.backingOffset = 200; b.backingSize = 16 })
			},
			wantErr: ErrQCOW2BackingFile,
		},
		{
			name: "encrypted_rejected",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.cryptMethod = 2 })
			},
			wantErr: ErrQCOW2Encrypted,
		},
		{
			name: "zstd_compression_rejected",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) {
					b.incompat = qcow2IncompatCompressionBit
					b.compressionType = 1 // zstd
				})
			},
			wantErr: ErrQCOW2UnsupportedCompression,
		},
		{
			name: "external_data_file_rejected",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.incompat = qcow2IncompatExternalDataBit })
			},
			wantErr: ErrQCOW2ExternalDataFile,
		},
		{
			name: "corrupt_bit_rejected",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.incompat = qcow2IncompatCorruptBit })
			},
			wantErr: ErrQCOW2Corrupt,
		},
		{
			name: "unknown_incompatible_feature_rejected",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.incompat = 1 << 4 }) // extended L2
			},
			wantErr: ErrQCOW2IncompatibleFeature,
		},
		{
			name: "cluster_bits_too_small",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.clusterBits = 8 })
			},
			wantErr: ErrQCOW2InvalidHeader,
		},
		{
			name: "cluster_bits_too_large",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.clusterBits = 22 })
			},
			wantErr: ErrQCOW2InvalidHeader,
		},
		{
			name: "virtual_size_not_multiple_of_512",
			build: func() []byte {
				return makeImg(func(b *qcow2Builder, _ []byte) { b.virtualSize = 1000 })
			},
			wantErr: ErrQCOW2InvalidHeader,
		},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := filepath.Join(dir, tc.name+".qcow2")
			dst := filepath.Join(dir, tc.name+".raw")
			if err := os.WriteFile(src, tc.build(), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := ConvertQCOW2ToRaw(context.Background(), src, dst, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ConvertQCOW2ToRaw(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
			if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
				t.Fatalf("failed conversion must not leave destination %s behind", dst)
			}
		})
	}
}
