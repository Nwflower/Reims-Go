package distro

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// AndroidBootMagic is BOOT_MAGIC ("ANDROID!") from AOSP mkbootimg/include/bootimg/bootimg.h.
	AndroidBootMagic = "ANDROID!"

	bootImgFixedPageSizeV3 = 4096
	bootImgMinHeaderV0     = 1632
	bootImgMinHeaderV3     = 1580
	bootImgMinHeaderV4     = 1584
	bootImgMaxPayloadBytes = 512 << 20 // 512 MiB sanity cap per section
)

var (
	ErrNotAndroidBootImage = errors.New("not an Android boot.img")
	ErrBootImageUnsupported = errors.New("unsupported Android boot.img header")
)

// AndroidBootImageInfo holds parsed metadata and section byte offsets for an
// AOSP boot.img (header versions v0, v1, v2, v3, or v4).
type AndroidBootImageInfo struct {
	HeaderVersion uint32
	HeaderSize    uint32
	PageSize      uint32
	OSVersion     uint32
	KernelSize    uint32
	KernelOffset  int64
	RamdiskSize   uint32
	RamdiskOffset int64
	SignatureSize uint32
	Cmdline       string
}

// AndroidBootImageInspector parses and extracts kernels and ramdisks from
// official Android boot.img (v0–v4) without external Python/unpack_bootimg tools.
type AndroidBootImageInspector struct{}

// InspectFile parses the Android boot.img header at path and verifies section bounds.
func (i AndroidBootImageInspector) InspectFile(path string) (AndroidBootImageInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return AndroidBootImageInfo{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return AndroidBootImageInfo{}, err
	}
	return i.Inspect(f, st.Size())
}

// Inspect parses an Android boot.img header from r (with optional totalSize > 0 for bounds checking).
func (AndroidBootImageInspector) Inspect(r io.Reader, totalSize int64) (AndroidBootImageInfo, error) {
	var hdr [bootImgMinHeaderV0]byte
	n, err := io.ReadFull(r, hdr[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return AndroidBootImageInfo{}, fmt.Errorf("%w: %v", ErrNotAndroidBootImage, err)
	}
	if n < 48 || string(hdr[0:8]) != AndroidBootMagic {
		return AndroidBootImageInfo{}, ErrNotAndroidBootImage
	}

	// Across AOSP bootimg.h v0..v4, header_version is fixed at byte offset 40..44.
	headerVersion := binary.LittleEndian.Uint32(hdr[40:44])
	var info AndroidBootImageInfo
	info.HeaderVersion = headerVersion

	switch headerVersion {
	case 0, 1, 2:
		if n < bootImgMinHeaderV0 {
			return AndroidBootImageInfo{}, fmt.Errorf("%w: truncated v%d header (%d bytes)", ErrBootImageUnsupported, headerVersion, n)
		}
		pageSize := binary.LittleEndian.Uint32(hdr[36:40])
		if pageSize < 2048 || pageSize > 65536 || (pageSize&(pageSize-1)) != 0 {
			return AndroidBootImageInfo{}, fmt.Errorf("%w: invalid v%d page_size %d", ErrBootImageUnsupported, headerVersion, pageSize)
		}
		info.PageSize = pageSize
		info.HeaderSize = bootImgMinHeaderV0
		info.KernelSize = binary.LittleEndian.Uint32(hdr[8:12])
		info.RamdiskSize = binary.LittleEndian.Uint32(hdr[16:20])
		info.OSVersion = binary.LittleEndian.Uint32(hdr[44:48])
		baseCmd := cString(hdr[64:576])
		extraCmd := cString(hdr[608:1632])
		info.Cmdline = strings.TrimSpace(baseCmd + " " + extraCmd)

	case 3, 4:
		minLen := bootImgMinHeaderV3
		if headerVersion == 4 {
			minLen = bootImgMinHeaderV4
		}
		if n < minLen {
			return AndroidBootImageInfo{}, fmt.Errorf("%w: truncated v%d header (%d bytes)", ErrBootImageUnsupported, headerVersion, n)
		}
		info.PageSize = bootImgFixedPageSizeV3
		info.KernelSize = binary.LittleEndian.Uint32(hdr[8:12])
		info.RamdiskSize = binary.LittleEndian.Uint32(hdr[12:16])
		info.OSVersion = binary.LittleEndian.Uint32(hdr[16:20])
		info.HeaderSize = binary.LittleEndian.Uint32(hdr[20:24])
		info.Cmdline = cString(hdr[44:1580])
		if headerVersion == 4 {
			info.SignatureSize = binary.LittleEndian.Uint32(hdr[1580:1584])
		}

	default:
		return AndroidBootImageInfo{}, fmt.Errorf("%w: header version %d", ErrBootImageUnsupported, headerVersion)
	}

	if info.KernelSize > bootImgMaxPayloadBytes || info.RamdiskSize > bootImgMaxPayloadBytes {
		return AndroidBootImageInfo{}, fmt.Errorf("%w: section size exceeds safety limit", ErrBootImageUnsupported)
	}

	ps := int64(info.PageSize)
	info.KernelOffset = ps
	info.RamdiskOffset = ps + alignUpInt64(int64(info.KernelSize), ps)

	if totalSize > 0 {
		kernelEnd := info.KernelOffset + int64(info.KernelSize)
		ramdiskEnd := info.RamdiskOffset + int64(info.RamdiskSize)
		if info.KernelSize > 0 && kernelEnd > totalSize {
			return AndroidBootImageInfo{}, fmt.Errorf("%w: kernel range [%d..%d) exceeds image size %d", ErrBootImageUnsupported, info.KernelOffset, kernelEnd, totalSize)
		}
		if info.RamdiskSize > 0 && ramdiskEnd > totalSize {
			return AndroidBootImageInfo{}, fmt.Errorf("%w: ramdisk range [%d..%d) exceeds image size %d", ErrBootImageUnsupported, info.RamdiskOffset, ramdiskEnd, totalSize)
		}
	}

	return info, nil
}

// ExtractKernelAndRamdisk extracts the kernel and optional ramdisk payloads from
// bootImgPath into outDir (`kernel` and, when present, `ramdisk.img`).
func (i AndroidBootImageInspector) ExtractKernelAndRamdisk(bootImgPath, outDir string) (kernelPath, ramdiskPath string, info AndroidBootImageInfo, err error) {
	info, err = i.InspectFile(bootImgPath)
	if err != nil {
		return "", "", AndroidBootImageInfo{}, err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", "", AndroidBootImageInfo{}, err
	}
	src, err := os.Open(bootImgPath)
	if err != nil {
		return "", "", AndroidBootImageInfo{}, err
	}
	defer src.Close()

	if info.KernelSize > 0 {
		kernelPath = filepath.Join(outDir, "kernel")
		if err := extractSection(src, info.KernelOffset, int64(info.KernelSize), kernelPath); err != nil {
			return "", "", AndroidBootImageInfo{}, fmt.Errorf("extract kernel: %w", err)
		}
	}
	if info.RamdiskSize > 0 {
		ramdiskPath = filepath.Join(outDir, "ramdisk.img")
		if err := extractSection(src, info.RamdiskOffset, int64(info.RamdiskSize), ramdiskPath); err != nil {
			return "", "", AndroidBootImageInfo{}, fmt.Errorf("extract ramdisk: %w", err)
		}
	}
	return kernelPath, ramdiskPath, info, nil
}

func extractSection(src *os.File, offset, length int64, dstPath string) error {
	if _, err := src.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.CopyN(dst, src, length)
	closeErr := dst.Close()
	if copyErr != nil {
		_ = os.Remove(dstPath)
		return copyErr
	}
	return closeErr
}

func alignUpInt64(v, align int64) int64 {
	if v == 0 {
		return 0
	}
	return (v + align - 1) &^ (align - 1)
}

func cString(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		b = b[:idx]
	}
	return strings.TrimSpace(string(b))
}
