// Package reimsos implements the strictly read-only Windows-side Preflight,
// disk/backing-chain Volume GUID guard, v1 filesystem/encryption policy gate,
// UEFI BootOrder/BootNext ownership validator, and anti-replay handoff nonce
// contract specified in docs/specs/reimsos-microhost-v1.md (v1.5).
//
// ZERO UEFI NVRAM writes, MOK changes, or OS reboots are performed by this
// package; all mutating transitions remain gated behind explicit user approval.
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
// malformed/truncated QCOW2 headers (version != 2/3 or < 72 bytes) as well as
// VHDX images whose differencing parent chain cannot be verified in v1.
// Plain raw/ISO files cleanly return ("", false, nil).
func InspectDiskBackingFile(path string) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	var hdr [qcow2MinHeaderBytes]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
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
		if backingOffset == 0 || backingSize == 0 {
			return "", false, nil
		}
		if backingSize > maxBackingPathBytes {
			return "", false, fmt.Errorf("%w: qcow2 backing file name too long (%d bytes)", ErrMalformedDiskImage, backingSize)
		}
		if _, err := f.Seek(int64(backingOffset), io.SeekStart); err != nil {
			return "", false, fmt.Errorf("%w: seek qcow2 backing offset %d: %v", ErrMalformedDiskImage, backingOffset, err)
		}
		buf := make([]byte, backingSize)
		if _, err := io.ReadFull(f, buf); err != nil {
			return "", false, fmt.Errorf("%w: read qcow2 backing path: %v", ErrMalformedDiskImage, err)
		}
		backing := strings.TrimSpace(string(buf))
		if backing == "" {
			return "", false, nil
		}
		if !filepath.IsAbs(backing) {
			backing = filepath.Join(filepath.Dir(path), backing)
		}
		return filepath.Clean(backing), true, nil
	}
	return "", false, nil
}

// VerifyDiskChainOffSystemDrive recursively inspects every disk in diskPaths
// and every QCOW2 backing-file ancestor, rejecting any entry whose resolved
// physical Volume GUID matches systemVolGUID, any unreadable reparse point,
// any malformed QCOW2, or any unverified VHDX image (v1.5 §5.1).
func VerifyDiskChainOffSystemDrive(diskPaths []string, systemVolGUID string, resolveVol func(string) (string, error)) ([]DiskChainEntry, error) {
	sysVol := strings.ToLower(strings.TrimSpace(systemVolGUID))
	if sysVol == "" {
		return nil, errors.New("system drive volume GUID is required")
	}
	if resolveVol == nil {
		resolveVol = ResolveVolumeGUID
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

			vol, err := resolveVol(cur)
			if err != nil {
				return nil, fmt.Errorf("resolve volume GUID for %s: %w", cur, err)
			}
			volNorm := strings.ToLower(strings.TrimSpace(vol))
			if volNorm == "" {
				return nil, fmt.Errorf("empty volume GUID for %s", cur)
			}
			entries = append(entries, DiskChainEntry{
				Path:       cur,
				VolumeGUID: volNorm,
				Depth:      depth,
			})
			if volNorm == sysVol {
				return entries, fmt.Errorf("%w: %s (depth=%d, vol=%s)", ErrDiskOnSystemDrive, cur, depth, volNorm)
			}

			backing, hasBacking, err := InspectDiskBackingFile(cur)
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
