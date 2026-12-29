// Package reimsos implements the Windows preflight and the ReimsOS handoff
// protocol. The host probe is read-only. Firmware mutations and reboot require
// explicit consent and caller-provided backends.
package reimsos

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	qcow2Magic          = uint32(0x514649fb) // "QFI\xfb"
	qcow2MinHeaderBytes = 72
	maxBackingChainSize = 16
	maxBackingPathBytes = 4096
)

var vhdxMagic = []byte("vhdxfile")

var (
	// ErrDiskOnSystemDrive indicates a VM disk image or one of its backing-chain
	// ancestors resides on the Windows system drive volume (v1.5 §5.1).
	ErrDiskOnSystemDrive = errors.New("VM disk or backing-chain image resides on Windows system drive; migrate to independent NTFS partition")
	// ErrBackingChainCycle indicates a cyclic or excessively deep QCOW2 backing chain.
	ErrBackingChainCycle = errors.New("cyclic or excessively deep QCOW2 backing chain")
	// ErrMalformedDiskImage indicates a truncated or unsupported QCOW2 header.
	ErrMalformedDiskImage = errors.New("malformed or unsupported QCOW2 image header")
	// ErrUnsupportedVHDXImage indicates a VHDX image whose differencing parent
	// locator chain cannot be proven off-system-drive in v1 (fail-closed per §5.1).
	ErrUnsupportedVHDXImage = errors.New("VHDX images are rejected by ReimsOS v1 disk guard until parent-locator inspection is implemented")
)

// DiskChainEntry records one resolved disk or backing-chain file and its
// physical Volume GUID.
type DiskChainEntry struct {
	Path       string `json:"path"`
	VolumeGUID string `json:"volume_guid"`
	Depth      int    `json:"depth"`
}

// InspectDiskBackingFile inspects path for QCOW2 backing chains and rejects
// malformed/truncated QCOW2 headers (v2: 72 bytes, v3: at least 104) and
// VHDX images whose differencing parent chain cannot be verified in v1.
// Plain raw/ISO files cleanly return ("", false, nil).
// Checks run on the exact handle used for header and backing name reads.
func InspectDiskBackingFile(path string, checks ...func(*os.File) error) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("not a regular disk image: %s", path)
	}
	for _, check := range checks {
		if err := check(f); err != nil {
			return "", false, err
		}
	}
	var hdr [104]byte
	n, err := f.ReadAt(hdr[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, err
	}

	ext := strings.ToLower(filepath.Ext(path))
	if (n >= len(vhdxMagic) && bytes.Equal(hdr[:len(vhdxMagic)], vhdxMagic)) || ext == ".vhdx" {
		return "", false, fmt.Errorf("%w: %s", ErrUnsupportedVHDXImage, path)
	}

	hasQCOW2Magic := n >= 4 && binary.BigEndian.Uint32(hdr[0:4]) == qcow2Magic
	if hasQCOW2Magic || ext == ".qcow2" {
		if !hasQCOW2Magic || n < qcow2MinHeaderBytes {
			return "", false, fmt.Errorf("%w: %s (read %d bytes)", ErrMalformedDiskImage, path, n)
		}
		version := binary.BigEndian.Uint32(hdr[4:8])
		if version != 2 && version != 3 {
			return "", false, fmt.Errorf("%w: %s has unsupported qcow2 version %d", ErrMalformedDiskImage, path, version)
		}
		backingOffset := binary.BigEndian.Uint64(hdr[8:16])
		backingSize := binary.BigEndian.Uint32(hdr[16:20])
		headerLen := uint64(qcow2MinHeaderBytes)
		fileLen := uint64(info.Size())
		if version == 3 {
			headerLen = uint64(binary.BigEndian.Uint32(hdr[100:104]))
			if n < len(hdr) || headerLen < uint64(len(hdr)) || headerLen > fileLen || headerLen%8 != 0 {
				return "", false, fmt.Errorf("%w: invalid v3 header length %d", ErrMalformedDiskImage, headerLen)
			}
		}
		if backingOffset == 0 && backingSize == 0 {
			return "", false, nil
		}
		if backingOffset < headerLen || backingSize == 0 || backingSize > maxBackingPathBytes ||
			backingOffset > fileLen || uint64(backingSize) > fileLen-backingOffset {
			return "", false, fmt.Errorf("%w: invalid backing range (%d,%d)", ErrMalformedDiskImage, backingOffset, backingSize)
		}
		buf := make([]byte, backingSize)
		if _, err := f.ReadAt(buf, int64(backingOffset)); err != nil {
			return "", false, fmt.Errorf("%w: backing path: %v", ErrMalformedDiskImage, err)
		}
		backing := string(buf)
		if !utf8.Valid(buf) || strings.TrimSpace(backing) == "" || strings.IndexByte(backing, 0) >= 0 {
			return "", false, fmt.Errorf("%w: invalid backing path", ErrMalformedDiskImage)
		}
		if !filepath.IsAbs(backing) {
			backing = filepath.Join(filepath.Dir(path), backing)
		}
		return filepath.Clean(backing), true, nil
	}
	return "", false, nil
}

// VolumeResolver must use the supplied open file. The zero value uses the
// platform's handle-based volume identity.
type VolumeResolver func(*os.File) (string, error)

func (resolve VolumeResolver) volumeID(f *os.File) (string, error) {
	if resolve == nil {
		resolve = volumeFromHandle
	}
	vol, err := resolve(f)
	if err != nil {
		return "", fmt.Errorf("resolve volume GUID: %w", err)
	}
	id := normalizeVolume(vol)
	if id == "" {
		return "", errors.New("empty volume GUID")
	}
	return id, nil
}

// VerifyDiskChainOffSystemDrive recursively inspects every disk in diskPaths
// and every QCOW2 backing-file ancestor, rejecting any entry whose resolved
// physical Volume GUID matches systemVolGUID, any unreadable reparse point,
// any malformed QCOW2, or any unverified VHDX image (v1.5 §5.1).
func VerifyDiskChainOffSystemDrive(diskPaths []string, systemVolGUID string, resolveVol VolumeResolver) ([]DiskChainEntry, error) {
	sysVol := normalizeVolume(systemVolGUID)
	if sysVol == "" {
		return nil, errors.New("system drive volume GUID is required")
	}
	if len(diskPaths) == 0 {
		return nil, errors.New("at least one VM disk path is required")
	}

	var entries []DiskChainEntry
	for _, rootDisk := range diskPaths {
		cur := filepath.Clean(strings.TrimSpace(rootDisk))
		if cur == "" || cur == "." {
			return nil, errors.New("empty disk path in VM disk list")
		}
		visited := make(map[string]bool)
		for depth := 0; ; depth++ {
			if depth >= maxBackingChainSize {
				return nil, fmt.Errorf("%w: exceeded depth %d starting from %s", ErrBackingChainCycle, maxBackingChainSize, rootDisk)
			}
			key := strings.ToLower(cur)
			if visited[key] {
				return nil, fmt.Errorf("%w: cycle at %s", ErrBackingChainCycle, cur)
			}
			visited[key] = true

			backing, hasBacking, err := InspectDiskBackingFile(cur, func(f *os.File) error {
				vol, err := resolveVol.volumeID(f)
				if err != nil {
					return err
				}
				entries = append(entries, DiskChainEntry{Path: cur, VolumeGUID: vol, Depth: depth})
				if vol == sysVol {
					return fmt.Errorf("%w: depth=%d, vol=%s", ErrDiskOnSystemDrive, depth, vol)
				}
				return nil
			})
			if err != nil {
				return entries, fmt.Errorf("inspect backing chain for %s: %w", cur, err)
			}
			if !hasBacking {
				break
			}
			cur = backing
		}
	}
	return entries, nil
}
