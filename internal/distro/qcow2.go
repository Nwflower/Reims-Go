package distro

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
)

const (
	qcow2Magic uint32 = 0x514649fb // "QFI\xfb"

	qcow2V2HeaderSize = 72
	qcow2V3HeaderSize = 104

	qcow2MinClusterBits  = 9        // 512 bytes
	qcow2MaxClusterBits  = 21       // 2 MiB
	qcow2MaxVirtualSize  = 1 << 40  // 1 TiB sanity cap
	qcow2MaxL1TableBytes = 32 << 20 // 32 MiB L1 metadata sanity cap
	qcow2L1BatchEntries  = 4096     // 32 KiB per streamed L1 batch

	qcow2IncompatDirtyBit        uint64 = 1 << 0
	qcow2IncompatCorruptBit      uint64 = 1 << 1
	qcow2IncompatExternalDataBit uint64 = 1 << 2
	qcow2IncompatCompressionBit  uint64 = 1 << 3

	qcow2L1OffsetMask   uint64 = 0x00fffffffffffe00
	qcow2L2OffsetMask   uint64 = 0x00fffffffffffe00
	qcow2L2Compressed   uint64 = 1 << 62
	qcow2L2AllZeroesBit uint64 = 1 << 0
)

// Typed errors returned by QCOW2 header inspection and conversion.
var (
	ErrQCOW2InvalidMagic           = errors.New("qcow2: invalid magic header")
	ErrQCOW2UnsupportedVersion     = errors.New("qcow2: unsupported format version")
	ErrQCOW2BackingFile            = errors.New("qcow2: backing files are not supported")
	ErrQCOW2Encrypted              = errors.New("qcow2: encrypted images are not supported")
	ErrQCOW2UnsupportedCompression = errors.New("qcow2: unsupported compression type")
	ErrQCOW2ExternalDataFile       = errors.New("qcow2: external data files are not supported")
	ErrQCOW2Corrupt                = errors.New("qcow2: image is corrupt or truncated")
	ErrQCOW2IncompatibleFeature    = errors.New("qcow2: unsupported incompatible feature bit")
	ErrQCOW2InvalidHeader          = errors.New("qcow2: invalid header geometry")
)

// QCOW2Header describes the validated metadata of a QCOW2 v2 or v3 disk image.
type QCOW2Header struct {
	Version              uint32
	ClusterBits          uint32
	ClusterSize          uint64
	VirtualSize          uint64
	L1Size               uint32
	L1TableOffset        uint64
	IncompatibleFeatures uint64
	HeaderLength         uint32
	CompressionType      uint8
}

// IsQCOW2File reports whether path begins with the QCOW2 magic bytes ("QFI\xfb").
func IsQCOW2File(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	return binary.BigEndian.Uint32(magic[:]) == qcow2Magic, nil
}

func parseQCOW2Header(r io.ReaderAt, fileSize uint64) (QCOW2Header, error) {
	if fileSize < qcow2V2HeaderSize {
		return QCOW2Header{}, fmt.Errorf("%w: file size %d is smaller than QCOW2 header", ErrQCOW2Corrupt, fileSize)
	}
	var base [qcow2V2HeaderSize]byte
	if _, err := r.ReadAt(base[:], 0); err != nil {
		return QCOW2Header{}, fmt.Errorf("%w: read header: %v", ErrQCOW2Corrupt, err)
	}
	if binary.BigEndian.Uint32(base[0:4]) != qcow2Magic {
		return QCOW2Header{}, ErrQCOW2InvalidMagic
	}

	version := binary.BigEndian.Uint32(base[4:8])
	if version != 2 && version != 3 {
		return QCOW2Header{}, fmt.Errorf("%w: version %d", ErrQCOW2UnsupportedVersion, version)
	}
	backingOffset := binary.BigEndian.Uint64(base[8:16])
	backingSize := binary.BigEndian.Uint32(base[16:20])
	if backingOffset != 0 || backingSize != 0 {
		return QCOW2Header{}, ErrQCOW2BackingFile
	}

	clusterBits := binary.BigEndian.Uint32(base[20:24])
	if clusterBits < qcow2MinClusterBits || clusterBits > qcow2MaxClusterBits {
		return QCOW2Header{}, fmt.Errorf("%w: cluster_bits=%d out of range [%d,%d]", ErrQCOW2InvalidHeader, clusterBits, qcow2MinClusterBits, qcow2MaxClusterBits)
	}
	clusterSize := uint64(1) << clusterBits

	virtualSize := binary.BigEndian.Uint64(base[24:32])
	if virtualSize == 0 || virtualSize%512 != 0 || virtualSize > math.MaxInt64 || virtualSize > qcow2MaxVirtualSize {
		return QCOW2Header{}, fmt.Errorf("%w: virtual size %d must be a positive multiple of 512 bytes within limit", ErrQCOW2InvalidHeader, virtualSize)
	}

	cryptMethod := binary.BigEndian.Uint32(base[32:36])
	if cryptMethod != 0 {
		return QCOW2Header{}, fmt.Errorf("%w: crypt_method=%d", ErrQCOW2Encrypted, cryptMethod)
	}

	hdr := QCOW2Header{
		Version:       version,
		ClusterBits:   clusterBits,
		ClusterSize:   clusterSize,
		VirtualSize:   virtualSize,
		L1Size:        binary.BigEndian.Uint32(base[36:40]),
		L1TableOffset: binary.BigEndian.Uint64(base[40:48]),
		HeaderLength:  qcow2V2HeaderSize,
	}

	if version == 3 {
		if err := parseQCOW2V3Ext(r, fileSize, &hdr); err != nil {
			return QCOW2Header{}, err
		}
	}

	l2EntriesPerTable := hdr.ClusterSize / 8
	totalClusters := (hdr.VirtualSize + hdr.ClusterSize - 1) / hdr.ClusterSize
	neededL1 := (totalClusters + l2EntriesPerTable - 1) / l2EntriesPerTable
	if uint64(hdr.L1Size) < neededL1 {
		return QCOW2Header{}, fmt.Errorf("%w: l1_size=%d too small for virtual_size=%d (need %d)", ErrQCOW2Corrupt, hdr.L1Size, hdr.VirtualSize, neededL1)
	}
	if hdr.L1Size > 0 {
		l1Bytes := uint64(hdr.L1Size) * 8
		if l1Bytes > qcow2MaxL1TableBytes {
			return QCOW2Header{}, fmt.Errorf("%w: l1 table size %d exceeds limit %d", ErrQCOW2InvalidHeader, l1Bytes, qcow2MaxL1TableBytes)
		}
		if hdr.L1TableOffset < hdr.ClusterSize || hdr.L1TableOffset%hdr.ClusterSize != 0 {
			return QCOW2Header{}, fmt.Errorf("%w: unaligned or overlapping l1_table_offset=0x%x", ErrQCOW2Corrupt, hdr.L1TableOffset)
		}
		if hdr.L1TableOffset > fileSize || l1Bytes > fileSize-hdr.L1TableOffset {
			return QCOW2Header{}, fmt.Errorf("%w: l1 table exceeds file size", ErrQCOW2Corrupt)
		}
	}
	return hdr, nil
}

func parseQCOW2V3Ext(r io.ReaderAt, fileSize uint64, hdr *QCOW2Header) error {
	if fileSize < qcow2V3HeaderSize {
		return fmt.Errorf("%w: file too small for QCOW2 v3 header", ErrQCOW2Corrupt)
	}
	var ext [qcow2V3HeaderSize - qcow2V2HeaderSize]byte
	if _, err := r.ReadAt(ext[:], qcow2V2HeaderSize); err != nil {
		return fmt.Errorf("%w: read v3 header: %v", ErrQCOW2Corrupt, err)
	}
	hdr.IncompatibleFeatures = binary.BigEndian.Uint64(ext[0:8])
	hdr.HeaderLength = binary.BigEndian.Uint32(ext[28:32])
	if hdr.HeaderLength < qcow2V3HeaderSize || uint64(hdr.HeaderLength) > hdr.ClusterSize || uint64(hdr.HeaderLength) > fileSize {
		return fmt.Errorf("%w: invalid v3 header_length=%d", ErrQCOW2InvalidHeader, hdr.HeaderLength)
	}

	if hdr.HeaderLength >= qcow2V3HeaderSize+1 {
		var comp [1]byte
		if _, err := r.ReadAt(comp[:], qcow2V3HeaderSize); err != nil {
			return fmt.Errorf("%w: read compression_type: %v", ErrQCOW2Corrupt, err)
		}
		hdr.CompressionType = comp[0]
		if hdr.CompressionType != 0 {
			return fmt.Errorf("%w: compression_type=%d (only deflate/zlib=0 is supported)", ErrQCOW2UnsupportedCompression, hdr.CompressionType)
		}
	} else if hdr.IncompatibleFeatures&qcow2IncompatCompressionBit != 0 {
		return fmt.Errorf("%w: compression_type feature bit set without header byte", ErrQCOW2InvalidHeader)
	}

	if hdr.IncompatibleFeatures&qcow2IncompatCorruptBit != 0 {
		return fmt.Errorf("%w: image has corrupt incompatible feature bit set", ErrQCOW2Corrupt)
	}
	if hdr.IncompatibleFeatures&qcow2IncompatExternalDataBit != 0 {
		return ErrQCOW2ExternalDataFile
	}

	allowed := qcow2IncompatDirtyBit | qcow2IncompatCompressionBit
	if unknown := hdr.IncompatibleFeatures &^ allowed; unknown != 0 {
		return fmt.Errorf("%w: unsupported feature mask 0x%x", ErrQCOW2IncompatibleFeature, unknown)
	}
	return nil
}

// ConvertQCOW2ToRaw converts a read-only QCOW2 v2/v3 image at srcPath into a
// sparse RAW disk image at dstPath without invoking qemu-img or any external
// binary. The destination file is written atomically via a sibling temporary
// file and rename.
func ConvertQCOW2ToRaw(ctx context.Context, srcPath, dstPath string, onProgress func(done, total int64)) (QCOW2Header, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return QCOW2Header{}, err
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return QCOW2Header{}, err
	}
	defer src.Close()

	info, err := src.Stat()
	if err != nil {
		return QCOW2Header{}, err
	}
	fileSize := uint64(info.Size())
	hdr, err := parseQCOW2Header(src, fileSize)
	if err != nil {
		return QCOW2Header{}, err
	}

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return QCOW2Header{}, err
	}
	tmp, err := os.CreateTemp(dstDir, "."+filepath.Base(dstPath)+".*.tmp")
	if err != nil {
		return QCOW2Header{}, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := setSparseFile(tmp); err != nil {
		return QCOW2Header{}, err
	}
	if err := tmp.Truncate(int64(hdr.VirtualSize)); err != nil {
		return QCOW2Header{}, fmt.Errorf("qcow2: pre-size raw output: %w", err)
	}

	if err := copyQCOW2Clusters(ctx, src, fileSize, tmp, hdr, onProgress); err != nil {
		return QCOW2Header{}, err
	}
	if err := tmp.Sync(); err != nil {
		return QCOW2Header{}, err
	}
	if err := tmp.Close(); err != nil {
		return QCOW2Header{}, err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return QCOW2Header{}, err
	}
	cleanupTmp = false
	return hdr, nil
}

func copyQCOW2Clusters(ctx context.Context, src io.ReaderAt, fileSize uint64, dst *os.File, hdr QCOW2Header, onProgress func(done, total int64)) error {
	l2EntriesPerTable := hdr.ClusterSize / 8
	totalClusters := (hdr.VirtualSize + hdr.ClusterSize - 1) / hdr.ClusterSize
	neededL1 := (totalClusters + l2EntriesPerTable - 1) / l2EntriesPerTable

	l1Count := uint64(hdr.L1Size)
	if l1Count > neededL1 {
		l1Count = neededL1
	}
	if l1Count == 0 {
		if onProgress != nil {
			onProgress(int64(hdr.VirtualSize), int64(hdr.VirtualSize))
		}
		return nil
	}

	l1BatchBuf := make([]byte, min(l1Count, qcow2L1BatchEntries)*8)
	l2Raw := make([]byte, hdr.ClusterSize)
	clusterBuf := make([]byte, hdr.ClusterSize)
	var compressedBuf []byte

	totalBytes := int64(hdr.VirtualSize)
	for batchStart := uint64(0); batchStart < l1Count; batchStart += qcow2L1BatchEntries {
		batchCount := min(uint64(qcow2L1BatchEntries), l1Count-batchStart)
		batchSlice := l1BatchBuf[:batchCount*8]
		if _, err := src.ReadAt(batchSlice, int64(hdr.L1TableOffset+batchStart*8)); err != nil {
			return fmt.Errorf("%w: read L1 table at index %d: %v", ErrQCOW2Corrupt, batchStart, err)
		}
		for relIdx := uint64(0); relIdx < batchCount; relIdx++ {
			l1Idx := batchStart + relIdx
			if err := ctx.Err(); err != nil {
				return err
			}
			l1Entry := binary.BigEndian.Uint64(batchSlice[relIdx*8 : (relIdx+1)*8])
			l2Offset := l1Entry & qcow2L1OffsetMask
			if l2Offset == 0 {
				if onProgress != nil {
					done := min((l1Idx+1)*l2EntriesPerTable*hdr.ClusterSize, hdr.VirtualSize)
					onProgress(int64(done), totalBytes)
				}
				continue
			}
			if l2Offset < hdr.ClusterSize || l2Offset%hdr.ClusterSize != 0 || l2Offset > fileSize || hdr.ClusterSize > fileSize-l2Offset {
				return fmt.Errorf("%w: invalid L2 table offset 0x%x at L1[%d]", ErrQCOW2Corrupt, l2Offset, l1Idx)
			}
			if _, err := src.ReadAt(l2Raw, int64(l2Offset)); err != nil {
				return fmt.Errorf("%w: read L2 table at 0x%x: %v", ErrQCOW2Corrupt, l2Offset, err)
			}

			for l2Idx := uint64(0); l2Idx < l2EntriesPerTable; l2Idx++ {
				guestOffset := (l1Idx*l2EntriesPerTable + l2Idx) * hdr.ClusterSize
				if guestOffset >= hdr.VirtualSize {
					break
				}
				if l2Idx&63 == 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				copyLen := min(hdr.ClusterSize, hdr.VirtualSize-guestOffset)
				l2Entry := binary.BigEndian.Uint64(l2Raw[l2Idx*8 : (l2Idx+1)*8])

				if err := copyOneQCOW2Cluster(src, fileSize, dst, hdr, l2Entry, guestOffset, copyLen, clusterBuf, &compressedBuf); err != nil {
					return err
				}
			}

			if onProgress != nil {
				done := min((l1Idx+1)*l2EntriesPerTable*hdr.ClusterSize, hdr.VirtualSize)
				onProgress(int64(done), totalBytes)
			}
		}
	}

	if onProgress != nil {
		onProgress(totalBytes, totalBytes)
	}
	return nil
}

func copyOneQCOW2Cluster(
	src io.ReaderAt,
	fileSize uint64,
	dst *os.File,
	hdr QCOW2Header,
	l2Entry uint64,
	guestOffset uint64,
	copyLen uint64,
	clusterBuf []byte,
	compressedBuf *[]byte,
) error {
	if l2Entry&qcow2L2Compressed != 0 {
		return copyCompressedCluster(src, fileSize, dst, hdr, l2Entry, guestOffset, copyLen, clusterBuf, compressedBuf)
	}
	if hdr.Version >= 3 && l2Entry&qcow2L2AllZeroesBit != 0 {
		return nil
	}
	hostOffset := l2Entry & qcow2L2OffsetMask
	if hostOffset == 0 {
		return nil
	}
	if hostOffset < hdr.ClusterSize || hostOffset%hdr.ClusterSize != 0 || hostOffset > fileSize || copyLen > fileSize-hostOffset {
		return fmt.Errorf("%w: invalid standard cluster offset 0x%x for guest 0x%x", ErrQCOW2Corrupt, hostOffset, guestOffset)
	}
	chunk := clusterBuf[:copyLen]
	if _, err := src.ReadAt(chunk, int64(hostOffset)); err != nil {
		return fmt.Errorf("%w: read cluster at 0x%x: %v", ErrQCOW2Corrupt, hostOffset, err)
	}
	if isAllZero(chunk) {
		return nil
	}
	if _, err := dst.WriteAt(chunk, int64(guestOffset)); err != nil {
		return fmt.Errorf("qcow2: write raw cluster at 0x%x: %w", guestOffset, err)
	}
	return nil
}

func copyCompressedCluster(
	src io.ReaderAt,
	fileSize uint64,
	dst *os.File,
	hdr QCOW2Header,
	l2Entry uint64,
	guestOffset uint64,
	copyLen uint64,
	clusterBuf []byte,
	compressedBuf *[]byte,
) error {
	// Per QCOW2 spec:
	//   x = 62 - (cluster_bits - 8)
	//   coffset = bits [0..x-1]
	//   nb_additional_sectors = bits [x..61]
	//   max_csize = (nb_additional_sectors + 1) * 512 - (coffset & 511)
	x := 62 - (hdr.ClusterBits - 8)
	offsetMask := (uint64(1) << x) - 1
	sectorsMask := (uint64(1) << (62 - x)) - 1

	coffset := l2Entry & offsetMask
	additionalSectors := (l2Entry >> x) & sectorsMask
	if coffset < uint64(hdr.HeaderLength) || coffset >= fileSize {
		return fmt.Errorf("%w: invalid compressed cluster offset 0x%x", ErrQCOW2Corrupt, coffset)
	}
	maxCSize := (additionalSectors+1)*512 - (coffset & 511)
	readLen := min(maxCSize, fileSize-coffset)
	if readLen == 0 {
		return fmt.Errorf("%w: empty compressed cluster at 0x%x", ErrQCOW2Corrupt, coffset)
	}

	if uint64(cap(*compressedBuf)) < readLen {
		*compressedBuf = make([]byte, readLen)
	}
	raw := (*compressedBuf)[:readLen]
	if _, err := src.ReadAt(raw, int64(coffset)); err != nil {
		return fmt.Errorf("%w: read compressed cluster at 0x%x: %v", ErrQCOW2Corrupt, coffset, err)
	}

	fr := flate.NewReader(bytes.NewReader(raw))
	n, inflateErr := io.ReadFull(fr, clusterBuf[:hdr.ClusterSize])
	closeErr := fr.Close()
	if inflateErr != nil {
		if !((errors.Is(inflateErr, io.EOF) || errors.Is(inflateErr, io.ErrUnexpectedEOF)) && uint64(n) >= copyLen) {
			return fmt.Errorf("%w: inflate compressed cluster for guest 0x%x: %v", ErrQCOW2Corrupt, guestOffset, inflateErr)
		}
	}
	if closeErr != nil {
		return fmt.Errorf("%w: finalize compressed cluster for guest 0x%x: %v", ErrQCOW2Corrupt, guestOffset, closeErr)
	}

	chunk := clusterBuf[:copyLen]
	if isAllZero(chunk) {
		return nil
	}
	if _, err := dst.WriteAt(chunk, int64(guestOffset)); err != nil {
		return fmt.Errorf("qcow2: write inflated cluster at 0x%x: %w", guestOffset, err)
	}
	return nil
}

func isAllZero(b []byte) bool {
	i := 0
	for ; i+8 <= len(b); i += 8 {
		if binary.LittleEndian.Uint64(b[i:i+8]) != 0 {
			return false
		}
	}
	for ; i < len(b); i++ {
		if b[i] != 0 {
			return false
		}
	}
	return true
}
