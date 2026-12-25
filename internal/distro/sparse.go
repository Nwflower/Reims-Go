package distro

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// AndroidSparseMagic is SPARSE_HEADER_MAGIC (0xED26FF3A) from AOSP libsparse/sparse_format.h.
	AndroidSparseMagic uint32 = 0xED26FF3A

	sparseMinFileHeaderSize  uint16 = 28
	sparseMinChunkHeaderSize uint16 = 12
	sparseMajorVersion       uint16 = 1

	chunkTypeRaw      uint16 = 0xCAC1
	chunkTypeFill     uint16 = 0xCAC2
	chunkTypeDontCare uint16 = 0xCAC3
	chunkTypeCRC32    uint16 = 0xCAC4

	maxSparseBlockSize   uint32 = 64 << 20        // 64 MiB sanity cap
	maxSparseVirtualSize uint64 = 1 << 40         // 1 TiB sanity cap
	sparseCopyBufSize           = 256 * 1024      // 256 KiB streaming buffer
)

var (
	ErrNotAndroidSparse    = errors.New("not an Android sparse image")
	ErrSparseInvalidHeader = errors.New("invalid Android sparse image header")
	ErrSparseInvalidChunk  = errors.New("invalid Android sparse chunk")
	ErrSparseChecksum      = errors.New("Android sparse image CRC32 checksum mismatch")
)

// AndroidSparseHeader describes the parsed header of an AOSP sparse image.
type AndroidSparseHeader struct {
	MajorVersion  uint16
	MinorVersion  uint16
	FileHdrSize   uint16
	ChunkHdrSize  uint16
	BlockSize     uint32
	TotalBlocks   uint32
	TotalChunks   uint32
	ImageChecksum uint32
	VirtualSize   uint64
}

// AndroidSparseResult summarizes a completed sparse-to-RAW conversion.
type AndroidSparseResult struct {
	Header         AndroidSparseHeader
	RawChunks      uint32
	FillChunks     uint32
	DontCareChunks uint32
	WrittenBytes   uint64
}

// AndroidSparseConverter inspects and converts AOSP sparse images (`0xED26FF3A`)
// into NTFS-sparse RAW disk images using only the Go standard library (zero
// simg2img / qemu-img dependency).
type AndroidSparseConverter struct{}

// IsSparseFile reports whether path begins with AndroidSparseMagic.
func (AndroidSparseConverter) IsSparseFile(path string) (bool, error) {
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
	return binary.LittleEndian.Uint32(magic[:]) == AndroidSparseMagic, nil
}

// Inspect reads and validates the Android sparse header from r.
func (AndroidSparseConverter) Inspect(r io.Reader) (AndroidSparseHeader, error) {
	var raw [sparseMinFileHeaderSize]byte
	if _, err := io.ReadFull(r, raw[:]); err != nil {
		return AndroidSparseHeader{}, fmt.Errorf("%w: %v", ErrNotAndroidSparse, err)
	}
	if binary.LittleEndian.Uint32(raw[0:4]) != AndroidSparseMagic {
		return AndroidSparseHeader{}, ErrNotAndroidSparse
	}
	hdr := AndroidSparseHeader{
		MajorVersion:  binary.LittleEndian.Uint16(raw[4:6]),
		MinorVersion:  binary.LittleEndian.Uint16(raw[6:8]),
		FileHdrSize:   binary.LittleEndian.Uint16(raw[8:10]),
		ChunkHdrSize:  binary.LittleEndian.Uint16(raw[10:12]),
		BlockSize:     binary.LittleEndian.Uint32(raw[12:16]),
		TotalBlocks:   binary.LittleEndian.Uint32(raw[16:20]),
		TotalChunks:   binary.LittleEndian.Uint32(raw[20:24]),
		ImageChecksum: binary.LittleEndian.Uint32(raw[24:28]),
	}
	if hdr.MajorVersion != sparseMajorVersion {
		return AndroidSparseHeader{}, fmt.Errorf("%w: unsupported major version %d", ErrSparseInvalidHeader, hdr.MajorVersion)
	}
	if hdr.FileHdrSize < sparseMinFileHeaderSize || hdr.ChunkHdrSize < sparseMinChunkHeaderSize {
		return AndroidSparseHeader{}, fmt.Errorf("%w: hdr sizes file=%d chunk=%d", ErrSparseInvalidHeader, hdr.FileHdrSize, hdr.ChunkHdrSize)
	}
	if hdr.BlockSize == 0 || hdr.BlockSize%4 != 0 || hdr.BlockSize > maxSparseBlockSize {
		return AndroidSparseHeader{}, fmt.Errorf("%w: invalid block size %d", ErrSparseInvalidHeader, hdr.BlockSize)
	}
	if hdr.TotalBlocks == 0 {
		return AndroidSparseHeader{}, fmt.Errorf("%w: total blocks must be positive", ErrSparseInvalidHeader)
	}
	vSize := uint64(hdr.TotalBlocks) * uint64(hdr.BlockSize)
	if vSize > maxSparseVirtualSize {
		return AndroidSparseHeader{}, fmt.Errorf("%w: virtual size %d exceeds limit", ErrSparseInvalidHeader, vSize)
	}
	hdr.VirtualSize = vSize
	return hdr, nil
}

// ConvertToRaw unpacks an Android sparse image at srcPath into a raw disk image
// at dstPath, marking the destination NTFS-sparse on Windows and committing atomically.
func (c AndroidSparseConverter) ConvertToRaw(ctx context.Context, srcPath, dstPath string) (AndroidSparseResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(srcPath) == "" || strings.TrimSpace(dstPath) == "" {
		return AndroidSparseResult{}, errors.New("sparse conversion requires source and destination paths")
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return AndroidSparseResult{}, fmt.Errorf("open sparse image: %w", err)
	}
	defer src.Close()

	hdr, err := c.Inspect(src)
	if err != nil {
		return AndroidSparseResult{}, err
	}
	if extra := int64(hdr.FileHdrSize - sparseMinFileHeaderSize); extra > 0 {
		if _, err := io.CopyN(io.Discard, src, extra); err != nil {
			return AndroidSparseResult{}, fmt.Errorf("%w: skip extended file header: %v", ErrSparseInvalidHeader, err)
		}
	}

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return AndroidSparseResult{}, fmt.Errorf("create output directory: %w", err)
	}
	tmp, err := os.CreateTemp(dstDir, ".reims-sparse-*.raw.tmp")
	if err != nil {
		return AndroidSparseResult{}, fmt.Errorf("create temp raw file: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	_ = setSparseFile(tmp)
	if err := tmp.Truncate(int64(hdr.VirtualSize)); err != nil {
		return AndroidSparseResult{}, fmt.Errorf("size output raw file: %w", err)
	}

	res := AndroidSparseResult{Header: hdr}
	var outBlock uint64
	var chunkHdr [sparseMinChunkHeaderSize]byte
	extraChunkHdr := int64(hdr.ChunkHdrSize - sparseMinChunkHeaderSize)
	copyBuf := make([]byte, sparseCopyBufSize)
	var hasher = crc32.NewIEEE()
	computeCRC := hdr.ImageChecksum != 0
	zeroBuf := make([]byte, sparseCopyBufSize)

	for idx := uint32(0); idx < hdr.TotalChunks; idx++ {
		if err := ctx.Err(); err != nil {
			return AndroidSparseResult{}, err
		}
		if _, err := io.ReadFull(src, chunkHdr[:]); err != nil {
			return AndroidSparseResult{}, fmt.Errorf("%w: read chunk %d header: %v", ErrSparseInvalidChunk, idx, err)
		}
		if extraChunkHdr > 0 {
			if _, err := io.CopyN(io.Discard, src, extraChunkHdr); err != nil {
				return AndroidSparseResult{}, fmt.Errorf("%w: skip chunk %d extra header: %v", ErrSparseInvalidChunk, idx, err)
			}
		}

		cType := binary.LittleEndian.Uint16(chunkHdr[0:2])
		cBlocks := uint64(binary.LittleEndian.Uint32(chunkHdr[4:8]))
		cTotal := uint64(binary.LittleEndian.Uint32(chunkHdr[8:12]))
		if cTotal < uint64(hdr.ChunkHdrSize) {
			return AndroidSparseResult{}, fmt.Errorf("%w: chunk %d total_sz %d < header %d", ErrSparseInvalidChunk, idx, cTotal, hdr.ChunkHdrSize)
		}
		dataBytes := cTotal - uint64(hdr.ChunkHdrSize)
		chunkOutBytes := cBlocks * uint64(hdr.BlockSize)
		if cBlocks > uint64(hdr.TotalBlocks) || outBlock > uint64(hdr.TotalBlocks)-cBlocks {
			return AndroidSparseResult{}, fmt.Errorf("%w: chunk %d exceeds total blocks (%d + %d > %d)", ErrSparseInvalidChunk, idx, outBlock, cBlocks, hdr.TotalBlocks)
		}
		outOffset := int64(outBlock * uint64(hdr.BlockSize))

		switch cType {
		case chunkTypeRaw:
			if dataBytes != chunkOutBytes {
				return AndroidSparseResult{}, fmt.Errorf("%w: RAW chunk %d payload %d != %d", ErrSparseInvalidChunk, idx, dataBytes, chunkOutBytes)
			}
			if _, err := tmp.Seek(outOffset, io.SeekStart); err != nil {
				return AndroidSparseResult{}, err
			}
			var dst io.Writer = tmp
			if computeCRC {
				dst = io.MultiWriter(tmp, hasher)
			}
			n, err := io.CopyBuffer(dst, io.LimitReader(src, int64(dataBytes)), copyBuf)
			if err != nil {
				return AndroidSparseResult{}, fmt.Errorf("copy RAW chunk %d: %w", idx, err)
			}
			if uint64(n) != dataBytes {
				return AndroidSparseResult{}, fmt.Errorf("%w: RAW chunk %d truncated (read %d of %d bytes)", ErrSparseInvalidChunk, idx, n, dataBytes)
			}
			res.RawChunks++
			res.WrittenBytes += chunkOutBytes

		case chunkTypeFill:
			if dataBytes != 4 {
				return AndroidSparseResult{}, fmt.Errorf("%w: FILL chunk %d payload %d != 4", ErrSparseInvalidChunk, idx, dataBytes)
			}
			var pat [4]byte
			if _, err := io.ReadFull(src, pat[:]); err != nil {
				return AndroidSparseResult{}, fmt.Errorf("%w: read FILL chunk %d: %v", ErrSparseInvalidChunk, idx, err)
			}
			if pat == [4]byte{0, 0, 0, 0} {
				if computeCRC {
					feedZeros(hasher, chunkOutBytes, zeroBuf)
				}
			} else {
				if _, err := tmp.Seek(outOffset, io.SeekStart); err != nil {
					return AndroidSparseResult{}, err
				}
				fillPattern(copyBuf, pat)
				var dst io.Writer = tmp
				if computeCRC {
					dst = io.MultiWriter(tmp, hasher)
				}
				if err := writeRepeated(dst, copyBuf, chunkOutBytes); err != nil {
					return AndroidSparseResult{}, fmt.Errorf("write FILL chunk %d: %w", idx, err)
				}
				res.WrittenBytes += chunkOutBytes
			}
			res.FillChunks++

		case chunkTypeDontCare:
			if dataBytes != 0 {
				return AndroidSparseResult{}, fmt.Errorf("%w: DONT_CARE chunk %d has non-zero payload %d", ErrSparseInvalidChunk, idx, dataBytes)
			}
			if computeCRC {
				feedZeros(hasher, chunkOutBytes, zeroBuf)
			}
			res.DontCareChunks++

		case chunkTypeCRC32:
			if cBlocks != 0 || dataBytes != 4 {
				return AndroidSparseResult{}, fmt.Errorf("%w: CRC32 chunk %d blocks=%d payload=%d", ErrSparseInvalidChunk, idx, cBlocks, dataBytes)
			}
			var expected [4]byte
			if _, err := io.ReadFull(src, expected[:]); err != nil {
				return AndroidSparseResult{}, fmt.Errorf("%w: read CRC32 chunk %d: %v", ErrSparseInvalidChunk, idx, err)
			}
			if computeCRC && hasher.Sum32() != binary.LittleEndian.Uint32(expected[:]) {
				return AndroidSparseResult{}, fmt.Errorf("%w: chunk %d", ErrSparseChecksum, idx)
			}

		default:
			return AndroidSparseResult{}, fmt.Errorf("%w: unknown chunk type 0x%04x at chunk %d", ErrSparseInvalidChunk, cType, idx)
		}

		outBlock += cBlocks
	}

	if outBlock != uint64(hdr.TotalBlocks) {
		return AndroidSparseResult{}, fmt.Errorf("%w: decoded %d blocks, header declared %d", ErrSparseInvalidChunk, outBlock, hdr.TotalBlocks)
	}
	if computeCRC && hasher.Sum32() != hdr.ImageChecksum {
		return AndroidSparseResult{}, fmt.Errorf("%w: got 0x%08x want 0x%08x", ErrSparseChecksum, hasher.Sum32(), hdr.ImageChecksum)
	}

	if err := tmp.Sync(); err != nil {
		return AndroidSparseResult{}, fmt.Errorf("sync output raw file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return AndroidSparseResult{}, fmt.Errorf("close output raw file: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return AndroidSparseResult{}, fmt.Errorf("commit raw file: %w", err)
	}
	committed = true
	return res, nil
}

func fillPattern(buf []byte, pat [4]byte) {
	for i := 0; i+4 <= len(buf); i += 4 {
		copy(buf[i:i+4], pat[:])
	}
}

func writeRepeated(dst io.Writer, patternBuf []byte, total uint64) error {
	rem := total
	for rem > 0 {
		n := uint64(len(patternBuf))
		if n > rem {
			n = rem
		}
		if _, err := dst.Write(patternBuf[:n]); err != nil {
			return err
		}
		rem -= n
	}
	return nil
}

func feedZeros(w io.Writer, total uint64, zeroBuf []byte) {
	rem := total
	for rem > 0 {
		n := uint64(len(zeroBuf))
		if n > rem {
			n = rem
		}
		_, _ = w.Write(zeroBuf[:n])
		rem -= n
	}
}

// CopySparseFile copies srcPath to dstPath preserving holes via NTFS sparse
// file marking and zero-chunk skipping, committing atomically via a temporary
// file in dstPath's directory.
func CopySparseFile(ctx context.Context, srcPath, dstPath string) error {
	srcPath = strings.TrimSpace(srcPath)
	dstPath = strings.TrimSpace(dstPath)
	if srcPath == "" || dstPath == "" {
		return errors.New("source and destination paths are required")
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open source disk: %w", err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat source disk: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("source disk %q is a directory", srcPath)
	}
	totalSize := info.Size()

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}
	tmp, err := os.CreateTemp(dstDir, ".sparse-copy-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary disk copy: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := setSparseFile(tmp); err != nil {
		return fmt.Errorf("mark sparse destination: %w", err)
	}
	if err := tmp.Truncate(totalSize); err != nil {
		return fmt.Errorf("size destination disk: %w", err)
	}

	const chunkSize = 1 << 20 // 1 MiB
	buf := make([]byte, chunkSize)
	var offset int64
	for offset < totalSize {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if !isAllZeroBytes(buf[:n]) {
				if _, werr := tmp.WriteAt(buf[:n], offset); werr != nil {
					return fmt.Errorf("write destination disk at %d: %w", offset, werr)
				}
			}
			offset += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("read source disk: %w", rerr)
		}
	}

	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync destination disk: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close destination disk: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("commit destination disk: %w", err)
	}
	committed = true
	return nil
}

func isAllZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
