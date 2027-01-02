package diskfs

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	// DefaultESPSizeMiB is the default raw GPT+FAT32 ESP image size (128 MiB).
	DefaultESPSizeMiB = 128
	// MinESPSizeMiB is the minimum disk size that satisfies FAT32's 65,525 cluster floor.
	MinESPSizeMiB = 40

	gptFirstPartLBA = uint64(2048) // 1 MiB aligned
	gptNumEntries   = uint64(128)
	gptEntrySize    = uint64(128)
	gptEntrySectors = gptNumEntries * gptEntrySize / SectorSize
)

// ESPBuilder assembles a pure-Go UEFI-compatible GPT disk image containing a
// single FAT32 EFI System Partition with full 8.3 + VFAT LFN support.
type ESPBuilder struct {
	SizeMiB       int
	VolumeLabel   string
	PartitionName string
	ModTime       time.Time
	root          *fatDirNode
}

type fatDirNode struct {
	entries []fatTreeEntry
}

type fatTreeEntry struct {
	name  string
	isDir bool
	data  []byte
	dir   *fatDirNode
}

type diskPiece struct {
	offset uint64
	data   []byte
}

// NewESPBuilder creates an ESPBuilder targeting sizeMiB (defaulting to
// DefaultESPSizeMiB when sizeMiB <= 0).
func NewESPBuilder(sizeMiB int) *ESPBuilder {
	if sizeMiB <= 0 {
		sizeMiB = DefaultESPSizeMiB
	}
	return &ESPBuilder{
		SizeMiB:       sizeMiB,
		VolumeLabel:   "OPENCORE",
		PartitionName: "EFI System Partition",
		root:          &fatDirNode{},
	}
}

// BuildESPImage writes a bootable GPT + FAT32 EFI System Partition raw image
// to dstPath containing all files in files. Paths ending in "/" create empty
// directories; all paths are inserted in deterministic sorted order.
func BuildESPImage(dstPath string, sizeMiB int, files map[string][]byte) error {
	b := NewESPBuilder(sizeMiB)
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		norm := strings.ReplaceAll(k, "\\", "/")
		if strings.HasSuffix(norm, "/") {
			if err := b.AddDir(norm); err != nil {
				return err
			}
			continue
		}
		if err := b.AddFile(norm, files[k]); err != nil {
			return err
		}
	}
	return b.WriteFile(dstPath)
}

func (b *ESPBuilder) ensureInit() {
	if b.root == nil {
		b.root = &fatDirNode{}
	}
	if b.SizeMiB <= 0 {
		b.SizeMiB = DefaultESPSizeMiB
	}
	if strings.TrimSpace(b.VolumeLabel) == "" {
		b.VolumeLabel = "OPENCORE"
	}
	if strings.TrimSpace(b.PartitionName) == "" {
		b.PartitionName = "EFI System Partition"
	}
}

// AddDir creates a directory (and any missing parent directories) in the ESP.
func (b *ESPBuilder) AddDir(relPath string) error {
	b.ensureInit()
	parts, err := splitFATPath(relPath)
	if err != nil {
		return err
	}
	return b.root.insert(parts, true, nil)
}

// AddFile adds a file (creating parent directories automatically) in the ESP.
func (b *ESPBuilder) AddFile(relPath string, data []byte) error {
	b.ensureInit()
	if uint64(len(data)) > math.MaxUint32 {
		return fmt.Errorf("%s exceeds FAT32 4 GiB file limit", relPath)
	}
	parts, err := splitFATPath(relPath)
	if err != nil {
		return err
	}
	cp := append([]byte(nil), data...)
	return b.root.insert(parts, false, cp)
}

// BuildBytes constructs the entire GPT + FAT32 disk image in memory.
func (b *ESPBuilder) BuildBytes() ([]byte, error) {
	diskSize, pieces, err := b.plan()
	if err != nil {
		return nil, err
	}
	out := make([]byte, diskSize)
	for _, p := range pieces {
		copy(out[p.offset:p.offset+uint64(len(p.data))], p.data)
	}
	return out, nil
}

// WriteFile writes the GPT + FAT32 disk image to dstPath, writing only active
// sectors/clusters so untouched regions remain sparse zero blocks where supported.
func (b *ESPBuilder) WriteFile(dstPath string) error {
	if strings.TrimSpace(dstPath) == "" {
		return fmt.Errorf("destination image path is empty")
	}
	diskSize, pieces, err := b.plan()
	if err != nil {
		return err
	}
	if dir := filepath.Dir(dstPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := f.Truncate(int64(diskSize)); err != nil {
		_ = f.Close()
		return err
	}
	for _, p := range pieces {
		if _, err := f.WriteAt(p.data, int64(p.offset)); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (b *ESPBuilder) plan() (uint64, []diskPiece, error) {
	b.ensureInit()
	if b.SizeMiB < MinESPSizeMiB {
		return 0, nil, fmt.Errorf("ESP image size %d MiB is below FAT32 minimum %d MiB", b.SizeMiB, MinESPSizeMiB)
	}
	diskSize := uint64(b.SizeMiB) << 20
	totalSectors := diskSize / SectorSize
	lastUsable := totalSectors - 1 - gptEntrySectors - 1
	if lastUsable <= gptFirstPartLBA {
		return 0, nil, fmt.Errorf("disk too small for GPT ESP layout")
	}
	partSectors := lastUsable - gptFirstPartLBA + 1

	diskGUID, err := randomGUID()
	if err != nil {
		return 0, nil, err
	}
	partGUID, err := randomGUID()
	if err != nil {
		return 0, nil, err
	}
	serial, err := randomUint32()
	if err != nil {
		return 0, nil, err
	}
	modTime := b.ModTime
	if modTime.IsZero() {
		modTime = time.Now().UTC()
	}

	fatPieces, err := buildFAT32Volume(partSectors*SectorSize, uint32(gptFirstPartLBA), b.VolumeLabel, serial, b.root, dosDateTime(modTime))
	if err != nil {
		return 0, nil, err
	}
	pieces := buildGPTPieces(totalSectors, diskGUID, partGUID, gptFirstPartLBA, lastUsable, b.PartitionName)
	partByteOff := gptFirstPartLBA * SectorSize
	for _, fp := range fatPieces {
		pieces = append(pieces, diskPiece{offset: partByteOff + fp.offset, data: fp.data})
	}
	for _, p := range pieces {
		if p.offset+uint64(len(p.data)) > diskSize {
			return 0, nil, fmt.Errorf("disk piece at %d exceeds image size %d", p.offset, diskSize)
		}
	}
	return diskSize, pieces, nil
}

func buildGPTPieces(totalSectors uint64, diskGUID, partGUID [16]byte, firstLBA, lastLBA uint64, partName string) []diskPiece {
	lastDiskLBA := totalSectors - 1
	lastUsable := lastDiskLBA - gptEntrySectors - 1

	// Protective MBR at LBA 0.
	mbr := make([]byte, SectorSize)
	pe := mbr[446:462]
	pe[1], pe[2], pe[3] = 0x00, 0x02, 0x00
	pe[4] = 0xee
	pe[5], pe[6], pe[7] = 0xff, 0xff, 0xff
	binary.LittleEndian.PutUint32(pe[8:12], 1)
	mbrSectors := totalSectors - 1
	if mbrSectors > math.MaxUint32 {
		mbrSectors = math.MaxUint32
	}
	binary.LittleEndian.PutUint32(pe[12:16], uint32(mbrSectors))
	mbr[510], mbr[511] = 0x55, 0xaa

	// 128-entry GPT partition table.
	entries := make([]byte, gptNumEntries*gptEntrySize)
	copy(entries[0:16], ESPTypeGUID[:])
	copy(entries[16:32], partGUID[:])
	binary.LittleEndian.PutUint64(entries[32:40], firstLBA)
	binary.LittleEndian.PutUint64(entries[40:48], lastLBA)
	nameU16 := utf16.Encode([]rune(partName))
	if len(nameU16) > 36 {
		nameU16 = nameU16[:36]
	}
	for i, u := range nameU16 {
		binary.LittleEndian.PutUint16(entries[56+i*2:58+i*2], u)
	}
	entriesCRC := crc32.ChecksumIEEE(entries)

	makeHeader := func(myLBA, altLBA, entriesLBA uint64) []byte {
		h := make([]byte, SectorSize)
		copy(h[0:8], "EFI PART")
		binary.LittleEndian.PutUint32(h[8:12], 0x00010000)
		binary.LittleEndian.PutUint32(h[12:16], 92)
		binary.LittleEndian.PutUint64(h[24:32], myLBA)
		binary.LittleEndian.PutUint64(h[32:40], altLBA)
		binary.LittleEndian.PutUint64(h[40:48], 2+gptEntrySectors)
		binary.LittleEndian.PutUint64(h[48:56], lastUsable)
		copy(h[56:72], diskGUID[:])
		binary.LittleEndian.PutUint64(h[72:80], entriesLBA)
		binary.LittleEndian.PutUint32(h[80:84], uint32(gptNumEntries))
		binary.LittleEndian.PutUint32(h[84:88], uint32(gptEntrySize))
		binary.LittleEndian.PutUint32(h[88:92], entriesCRC)
		binary.LittleEndian.PutUint32(h[16:20], crc32.ChecksumIEEE(h[:92]))
		return h
	}

	backupEntriesLBA := lastDiskLBA - gptEntrySectors
	backupEntries := append([]byte(nil), entries...)
	return []diskPiece{
		{offset: 0, data: mbr},
		{offset: SectorSize, data: makeHeader(1, lastDiskLBA, 2)},
		{offset: 2 * SectorSize, data: entries},
		{offset: backupEntriesLBA * SectorSize, data: backupEntries},
		{offset: lastDiskLBA * SectorSize, data: makeHeader(lastDiskLBA, 1, backupEntriesLBA)},
	}
}

func randomGUID() ([16]byte, error) {
	var g [16]byte
	if _, err := rand.Read(g[:]); err != nil {
		return g, err
	}
	g[7] = (g[7] & 0x0f) | 0x40
	g[8] = (g[8] & 0x3f) | 0x80
	return g, nil
}

func randomUint32() (uint32, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b[:]), nil
}
