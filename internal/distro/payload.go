package distro

import (
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

const (
	// AndroidPayloadMagic is "CrAU" from AOSP system/update_engine/payload_constants.h.
	AndroidPayloadMagic = "CrAU"

	// AndroidPayloadVersionV2 is the standard AOSP A/B OTA payload file format version.
	AndroidPayloadVersionV2 uint64 = 2

	payloadHeaderSizeV2      = 4 + 8 + 8 + 4 // magic + version + manifest_size + metadata_sig_size
	payloadDefaultBlockSize  = 4096
	maxPayloadManifestBytes  = 64 << 20  // 64 MiB sanity cap
	maxPayloadBlockSize      = 64 << 20  // 64 MiB sanity cap
	maxPayloadPartitionBytes = 128 << 30 // 128 GiB sanity cap
	maxPayloadOpDataBytes    = 256 << 20 // 256 MiB per-op compressed blob cap
	payloadExtentSparseHole  = ^uint64(0)
	oppoEncryptedMagic       = "OPPOENCRYPT!"
)

// AndroidPayloadOpType matches InstallOperation.Type in AOSP update_metadata.proto.
type AndroidPayloadOpType uint32

const (
	PayloadOpReplace      AndroidPayloadOpType = 0
	PayloadOpReplaceBZ    AndroidPayloadOpType = 1
	PayloadOpMove         AndroidPayloadOpType = 2
	PayloadOpBSDiff       AndroidPayloadOpType = 3
	PayloadOpSourceCopy   AndroidPayloadOpType = 4
	PayloadOpSourceBSDiff AndroidPayloadOpType = 5
	PayloadOpZero         AndroidPayloadOpType = 6
	PayloadOpDiscard      AndroidPayloadOpType = 7
	PayloadOpReplaceXZ    AndroidPayloadOpType = 8
	PayloadOpPuffDiff     AndroidPayloadOpType = 9
	PayloadOpBrotliBSDiff AndroidPayloadOpType = 10
	PayloadOpLZ4DiffBSD   AndroidPayloadOpType = 11
	PayloadOpLZ4DiffPuff  AndroidPayloadOpType = 12
	PayloadOpReplaceZSTD  AndroidPayloadOpType = 14
)

func (t AndroidPayloadOpType) String() string {
	switch t {
	case PayloadOpReplace:
		return "REPLACE"
	case PayloadOpReplaceBZ:
		return "REPLACE_BZ"
	case PayloadOpMove:
		return "MOVE"
	case PayloadOpBSDiff:
		return "BSDIFF"
	case PayloadOpSourceCopy:
		return "SOURCE_COPY"
	case PayloadOpSourceBSDiff:
		return "SOURCE_BSDIFF"
	case PayloadOpZero:
		return "ZERO"
	case PayloadOpDiscard:
		return "DISCARD"
	case PayloadOpReplaceXZ:
		return "REPLACE_XZ"
	case PayloadOpPuffDiff:
		return "PUFFDIFF"
	case PayloadOpBrotliBSDiff:
		return "BROTLI_BSDIFF"
	case PayloadOpLZ4DiffBSD:
		return "LZ4DIFF_BSDIFF"
	case PayloadOpLZ4DiffPuff:
		return "LZ4DIFF_PUFFDIFF"
	case PayloadOpReplaceZSTD:
		return "ZSTD"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", uint32(t))
	}
}

func (t AndroidPayloadOpType) isFullSupported() bool {
	switch t {
	case PayloadOpReplace, PayloadOpReplaceBZ, PayloadOpZero, PayloadOpDiscard, PayloadOpReplaceXZ, PayloadOpReplaceZSTD:
		return true
	default:
		return false
	}
}

var (
	ErrNotAndroidPayload         = errors.New("not an Android A/B OTA payload")
	ErrPayloadEncryptedOEM       = errors.New("encrypted OEM ROM package (e.g. OPPO .ozip) is not supported; supply an unencrypted official package")
	ErrPayloadCompressedInZip    = errors.New("payload.bin inside ZIP is compressed (not STORE); extract payload.bin before importing")
	ErrPayloadUnsupportedVersion = errors.New("unsupported Android payload format version")
	ErrPayloadInvalidManifest    = errors.New("invalid Android payload manifest")
	ErrPayloadPartitionNotFound  = errors.New("partition not found in Android payload")
	ErrPayloadIncremental        = errors.New("incremental/delta OTA payload is not supported; supply a full official OTA package")
	ErrPayloadChecksumMismatch   = errors.New("Android payload SHA-256 checksum mismatch")
)

// AndroidPayloadExtent represents a contiguous block range inside a partition.
type AndroidPayloadExtent struct {
	StartBlock uint64
	NumBlocks  uint64
}

// AndroidPayloadOperation represents one InstallOperation from update_metadata.proto.
type AndroidPayloadOperation struct {
	Type           AndroidPayloadOpType
	DataOffset     uint64
	DataLength     uint64
	SrcExtents     []AndroidPayloadExtent
	DstExtents     []AndroidPayloadExtent
	DataSHA256Hash []byte
}

// AndroidPayloadPartition describes one PartitionUpdate entry in the manifest.
type AndroidPayloadPartition struct {
	Name           string
	Size           uint64
	SHA256         []byte
	SHA256Hex      string
	RequiresSource bool
	Operations     []AndroidPayloadOperation
}

// AndroidPayloadManifest holds the parsed metadata of an Android A/B OTA payload.bin.
type AndroidPayloadManifest struct {
	FileFormatVersion  uint64
	BlockSize          uint32
	MinorVersion       uint32
	IsFullPayload      bool
	SecurityPatchLevel string
	DataBlobOffset     int64
	Partitions         []AndroidPayloadPartition
}

// AndroidPayloadExtractResult summarizes an extracted partition image.
type AndroidPayloadExtractResult struct {
	PartitionName   string
	OutputPath      string
	Size            uint64
	SHA256Hex       string
	SHA256Verified  bool
	OperationsTotal int
}

// AndroidPayloadExtractor opens official Android A/B OTA payload.bin files (or
// OTA .zip archives with a stored payload.bin) without external payload-dumper tools.
type AndroidPayloadExtractor struct{}

// AndroidPayloadReader inspects and extracts partitions from an opened Android A/B OTA payload.
type AndroidPayloadReader struct {
	file       *os.File
	baseOffset int64
	size       int64
	manifest   AndroidPayloadManifest
}

// Open opens either a standalone payload.bin or an OTA .zip file containing an
// uncompressed (STORE) payload.bin entry.
func (AndroidPayloadExtractor) Open(path string) (*AndroidPayloadReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if st.Size() < 12 {
		_ = f.Close()
		return nil, ErrNotAndroidPayload
	}

	var probe [12]byte
	if _, err := io.ReadFull(io.NewSectionReader(f, 0, int64(len(probe))), probe[:]); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%w: %v", ErrNotAndroidPayload, err)
	}
	if string(probe[:len(oppoEncryptedMagic)]) == oppoEncryptedMagic {
		_ = f.Close()
		return nil, ErrPayloadEncryptedOEM
	}

	baseOffset := int64(0)
	payloadSize := st.Size()

	if bytes.Equal(probe[:4], []byte{'P', 'K', 0x03, 0x04}) {
		zr, err := zip.NewReader(f, st.Size())
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("%w: invalid zip: %v", ErrNotAndroidPayload, err)
		}
		var target *zip.File
		for _, zf := range zr.File {
			clean := strings.TrimPrefix(strings.ReplaceAll(zf.Name, "\\", "/"), "./")
			if clean == "payload.bin" || strings.HasSuffix(clean, "/payload.bin") {
				target = zf
				break
			}
		}
		if target == nil {
			_ = f.Close()
			return nil, fmt.Errorf("%w: zip archive does not contain payload.bin", ErrNotAndroidPayload)
		}
		if target.Method != zip.Store {
			_ = f.Close()
			return nil, ErrPayloadCompressedInZip
		}
		off, err := target.DataOffset()
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("%w: locate payload.bin in zip: %v", ErrNotAndroidPayload, err)
		}
		baseOffset = off
		payloadSize = int64(target.UncompressedSize64)
	}

	manifest, err := parseAndroidPayloadManifest(io.NewSectionReader(f, baseOffset, payloadSize), payloadSize)
	if err != nil {
		_ = f.Close()
		return nil, err
	}

	return &AndroidPayloadReader{
		file:       f,
		baseOffset: baseOffset,
		size:       payloadSize,
		manifest:   manifest,
	}, nil
}

// Close closes the underlying file handle.
func (r *AndroidPayloadReader) Close() error {
	if r == nil || r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// Manifest returns the parsed payload metadata and partition table.
func (r *AndroidPayloadReader) Manifest() AndroidPayloadManifest {
	return r.manifest
}

// Partition looks up a partition by name (case-sensitive, matching AOSP names like "boot", "system", "vendor").
func (r *AndroidPayloadReader) Partition(name string) (AndroidPayloadPartition, bool) {
	for _, p := range r.manifest.Partitions {
		if p.Name == name {
			return p, true
		}
	}
	return AndroidPayloadPartition{}, false
}

// ExtractPartition materializes the named partition into destPath as an NTFS-sparse RAW image,
// verifying every operation's data_sha256_hash (if present) and the final partition SHA-256 (if present).
func (r *AndroidPayloadReader) ExtractPartition(ctx context.Context, name, destPath string) (AndroidPayloadExtractResult, error) {
	if r == nil || r.file == nil {
		return AndroidPayloadExtractResult{}, errors.New("payload reader is closed")
	}
	part, ok := r.Partition(name)
	if !ok {
		return AndroidPayloadExtractResult{}, fmt.Errorf("%w: %q", ErrPayloadPartitionNotFound, name)
	}
	if part.RequiresSource {
		return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q requires source blocks", ErrPayloadIncremental, name)
	}
	for _, op := range part.Operations {
		if len(op.SrcExtents) > 0 || !op.Type.isFullSupported() {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q uses %s", ErrPayloadIncremental, name, op.Type.String())
		}
	}

	blockSize := uint64(r.manifest.BlockSize)
	targetSize := part.Size
	if targetSize > maxPayloadPartitionBytes {
		return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q size %d exceeds limit", ErrPayloadInvalidManifest, name, targetSize)
	}
	var alignedLimit uint64
	if targetSize > 0 {
		blocks := (targetSize + blockSize - 1) / blockSize
		var err error
		alignedLimit, err = checkedMul64(blocks, blockSize)
		if err != nil {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q aligned size overflow", ErrPayloadInvalidManifest, name)
		}
	}
	for opIdx, op := range part.Operations {
		var opDecodedBytes uint64
		for _, ext := range op.DstExtents {
			if ext.NumBlocks == 0 {
				continue
			}
			extBytes, err := checkedMul64(ext.NumBlocks, blockSize)
			if err != nil {
				return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d extent size overflow", ErrPayloadInvalidManifest, name, opIdx)
			}
			opDecodedBytes, err = checkedAdd64(opDecodedBytes, extBytes)
			if err != nil || opDecodedBytes > maxPayloadPartitionBytes {
				return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d decoded extent bytes exceed limit", ErrPayloadInvalidManifest, name, opIdx)
			}
			if ext.StartBlock == payloadExtentSparseHole {
				continue
			}
			endBlock, err := checkedAdd64(ext.StartBlock, ext.NumBlocks)
			if err != nil {
				return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d extent block overflow", ErrPayloadInvalidManifest, name, opIdx)
			}
			endBytes, err := checkedMul64(endBlock, blockSize)
			if err != nil {
				return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d extent byte end overflow", ErrPayloadInvalidManifest, name, opIdx)
			}
			if part.Size == 0 {
				if endBytes > targetSize {
					targetSize = endBytes
				}
			} else if endBytes > alignedLimit {
				return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d extent end %d exceeds declared size %d", ErrPayloadInvalidManifest, name, opIdx, endBytes, part.Size)
			}
		}
		if targetSize > maxPayloadPartitionBytes {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q size %d exceeds limit", ErrPayloadInvalidManifest, name, targetSize)
		}
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("create output dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(destPath), ".reims-payload-*.tmp")
	if err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("create temp partition file: %w", err)
	}
	tmpPath := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	_ = setSparseFile(tmpFile)
	if err := tmpFile.Truncate(int64(targetSize)); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("size output image to %d bytes: %w", targetSize, err)
	}

	var maxWrittenEnd uint64
	zeroBuf := make([]byte, 64*1024)

	for opIdx, op := range part.Operations {
		if err := ctx.Err(); err != nil {
			return AndroidPayloadExtractResult{}, err
		}
		if op.Type == PayloadOpZero || op.Type == PayloadOpDiscard {
			for _, ext := range op.DstExtents {
				if ext.StartBlock == payloadExtentSparseHole || ext.NumBlocks == 0 {
					continue
				}
				off, err := checkedMul64(ext.StartBlock, blockSize)
				if err != nil || off >= targetSize || off >= maxWrittenEnd {
					continue
				}
				length, err := checkedMul64(ext.NumBlocks, blockSize)
				if err != nil {
					return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d zero length overflow", ErrPayloadInvalidManifest, name, opIdx)
				}
				if maxLen := targetSize - off; length > maxLen {
					length = maxLen
				}
				if err := writeZerosAt(ctx, tmpFile, int64(off), length, zeroBuf); err != nil {
					return AndroidPayloadExtractResult{}, fmt.Errorf("partition %q op %d zero: %w", name, opIdx, err)
				}
			}
			continue
		}

		if op.DataLength > maxPayloadOpDataBytes {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d data length %d exceeds limit", ErrPayloadInvalidManifest, name, opIdx, op.DataLength)
		}
		if op.DataOffset > uint64(math.MaxInt64) || op.DataLength > uint64(math.MaxInt64) {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d blob offset/length overflow", ErrPayloadInvalidManifest, name, opIdx)
		}
		if int64(op.DataOffset) > math.MaxInt64-r.manifest.DataBlobOffset {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d blob start overflow", ErrPayloadInvalidManifest, name, opIdx)
		}
		blobStart := r.manifest.DataBlobOffset + int64(op.DataOffset)
		if int64(op.DataLength) > math.MaxInt64-blobStart {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d blob end overflow", ErrPayloadInvalidManifest, name, opIdx)
		}
		blobEnd := blobStart + int64(op.DataLength)
		if blobStart < r.manifest.DataBlobOffset || blobEnd > r.size {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d blob out of bounds", ErrPayloadInvalidManifest, name, opIdx)
		}

		rawBlob := make([]byte, op.DataLength)
		if _, err := io.ReadFull(io.NewSectionReader(r.file, r.baseOffset+blobStart, int64(op.DataLength)), rawBlob); err != nil {
			return AndroidPayloadExtractResult{}, fmt.Errorf("partition %q op %d read blob: %w", name, opIdx, err)
		}
		if len(op.DataSHA256Hash) > 0 {
			sum := sha256.Sum256(rawBlob)
			if !bytes.Equal(sum[:], op.DataSHA256Hash) {
				return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q op %d data hash mismatch", ErrPayloadChecksumMismatch, name, opIdx)
			}
		}

		srcReader, cleanup, err := openOpDecoder(op.Type, rawBlob)
		if err != nil {
			return AndroidPayloadExtractResult{}, fmt.Errorf("partition %q op %d decode %s: %w", name, opIdx, op.Type.String(), err)
		}

		var writeErr error
		for _, ext := range op.DstExtents {
			if ext.NumBlocks == 0 {
				continue
			}
			extentBytes, err := checkedMul64(ext.NumBlocks, blockSize)
			if err != nil {
				writeErr = err
				break
			}
			if ext.StartBlock == payloadExtentSparseHole {
				if _, err := io.CopyN(io.Discard, srcReader, int64(extentBytes)); err != nil {
					writeErr = err
					break
				}
				continue
			}
			off, err := checkedMul64(ext.StartBlock, blockSize)
			if err != nil {
				writeErr = err
				break
			}
			if off >= targetSize {
				if _, err := io.CopyN(io.Discard, srcReader, int64(extentBytes)); err != nil {
					writeErr = err
					break
				}
				continue
			}
			writeBytes := extentBytes
			if rem := targetSize - off; writeBytes > rem {
				writeBytes = rem
			}
			if err := copyToOffset(ctx, tmpFile, int64(off), srcReader, writeBytes); err != nil {
				writeErr = err
				break
			}
			if trailing := extentBytes - writeBytes; trailing > 0 {
				if _, err := io.CopyN(io.Discard, srcReader, int64(trailing)); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
					writeErr = err
					break
				}
			}
			if end := off + writeBytes; end > maxWrittenEnd {
				maxWrittenEnd = end
			}
		}
		cleanup()
		if writeErr != nil {
			return AndroidPayloadExtractResult{}, fmt.Errorf("partition %q op %d write: %w", name, opIdx, writeErr)
		}
	}

	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("rewind temp partition: %w", err)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, tmpFile); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("hash extracted partition: %w", err)
	}
	actualHash := hasher.Sum(nil)
	verified := false
	if len(part.SHA256) > 0 {
		if !bytes.Equal(actualHash, part.SHA256) {
			return AndroidPayloadExtractResult{}, fmt.Errorf("%w: partition %q expected %s got %s",
				ErrPayloadChecksumMismatch, name, hex.EncodeToString(part.SHA256), hex.EncodeToString(actualHash))
		}
		verified = true
	}

	if err := tmpFile.Sync(); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("sync temp partition: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("close temp partition: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return AndroidPayloadExtractResult{}, fmt.Errorf("commit extracted partition: %w", err)
	}
	committed = true

	return AndroidPayloadExtractResult{
		PartitionName:   name,
		OutputPath:      destPath,
		Size:            targetSize,
		SHA256Hex:       hex.EncodeToString(actualHash),
		SHA256Verified:  verified,
		OperationsTotal: len(part.Operations),
	}, nil
}

func openOpDecoder(opType AndroidPayloadOpType, raw []byte) (io.Reader, func(), error) {
	noop := func() {}
	switch opType {
	case PayloadOpReplace:
		return bytes.NewReader(raw), noop, nil
	case PayloadOpReplaceBZ:
		return bzip2.NewReader(bytes.NewReader(raw)), noop, nil
	case PayloadOpReplaceXZ:
		xr, err := xz.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, noop, err
		}
		return xr, noop, nil
	case PayloadOpReplaceZSTD:
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, noop, err
		}
		return zr, zr.Close, nil
	default:
		return nil, noop, fmt.Errorf("unsupported op %s", opType.String())
	}
}

func checkedAdd64(a, b uint64) (uint64, error) {
	sum, carry := bits.Add64(a, b, 0)
	if carry != 0 {
		return 0, fmt.Errorf("%w: uint64 addition overflow", ErrPayloadInvalidManifest)
	}
	return sum, nil
}

func checkedMul64(a, b uint64) (uint64, error) {
	hi, lo := bits.Mul64(a, b)
	if hi != 0 {
		return 0, fmt.Errorf("%w: uint64 multiplication overflow", ErrPayloadInvalidManifest)
	}
	return lo, nil
}

func writeZerosAt(ctx context.Context, f *os.File, off int64, length uint64, zeroBuf []byte) error {
	rem := length
	cur := off
	for rem > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := uint64(len(zeroBuf))
		if rem < chunk {
			chunk = rem
		}
		if _, err := f.WriteAt(zeroBuf[:chunk], cur); err != nil {
			return err
		}
		cur += int64(chunk)
		rem -= chunk
	}
	return nil
}

func copyToOffset(ctx context.Context, f *os.File, off int64, src io.Reader, length uint64) error {
	buf := make([]byte, 64*1024)
	rem := length
	cur := off
	for rem > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := uint64(len(buf))
		if rem < want {
			want = rem
		}
		n, err := io.ReadFull(src, buf[:want])
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if n > 0 {
					if _, werr := f.WriteAt(buf[:n], cur); werr != nil {
						return werr
					}
				}
				return nil
			}
			return err
		}
		if _, werr := f.WriteAt(buf[:n], cur); werr != nil {
			return werr
		}
		cur += int64(n)
		rem -= uint64(n)
	}
	return nil
}

func parseAndroidPayloadManifest(r io.Reader, totalSize int64) (AndroidPayloadManifest, error) {
	if totalSize < payloadHeaderSizeV2 {
		return AndroidPayloadManifest{}, ErrNotAndroidPayload
	}
	var hdr [payloadHeaderSizeV2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: %v", ErrNotAndroidPayload, err)
	}
	if string(hdr[0:4]) != AndroidPayloadMagic {
		return AndroidPayloadManifest{}, ErrNotAndroidPayload
	}
	version := binary.BigEndian.Uint64(hdr[4:12])
	if version != AndroidPayloadVersionV2 {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: got %d (only v2 supported)", ErrPayloadUnsupportedVersion, version)
	}
	manifestSize := binary.BigEndian.Uint64(hdr[12:20])
	metaSigSize := binary.BigEndian.Uint32(hdr[20:24])
	if manifestSize == 0 || manifestSize > maxPayloadManifestBytes {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: manifest size %d out of range", ErrPayloadInvalidManifest, manifestSize)
	}
	dataOffset := int64(payloadHeaderSizeV2) + int64(manifestSize) + int64(metaSigSize)
	if dataOffset > totalSize {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: manifest + signature (%d) exceeds payload size (%d)", ErrPayloadInvalidManifest, dataOffset, totalSize)
	}

	manifestBytes := make([]byte, manifestSize)
	if _, err := io.ReadFull(r, manifestBytes); err != nil {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: read manifest: %v", ErrPayloadInvalidManifest, err)
	}

	m, err := decodeDeltaArchiveManifest(manifestBytes)
	if err != nil {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: %v", ErrPayloadInvalidManifest, err)
	}
	m.FileFormatVersion = version
	m.DataBlobOffset = dataOffset
	if m.BlockSize == 0 {
		m.BlockSize = payloadDefaultBlockSize
	}
	if m.BlockSize > maxPayloadBlockSize || (m.BlockSize&(m.BlockSize-1)) != 0 {
		return AndroidPayloadManifest{}, fmt.Errorf("%w: invalid block_size %d", ErrPayloadInvalidManifest, m.BlockSize)
	}
	m.IsFullPayload = m.MinorVersion == 0
	for i := range m.Partitions {
		if m.Partitions[i].RequiresSource {
			m.IsFullPayload = false
		}
	}
	return m, nil
}
