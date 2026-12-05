package opencore

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/Nwflower/reims-go/internal/host"
)

const (
	sectorSize    = 512
	maxReadBytes  = 16 << 20 // 16 MiB safety cap matching upstream reims-ctl
	qcow2Mask     = 0x00fffffffffffe00
	qcow2Copied   = uint64(1) << 63
	qcow2Compress = uint64(1) << 62
	fatEOC        = uint32(0x0ffffff8)
)

var (
	gptESPTypeGUID = [16]byte{
		0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11,
		0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b,
	}
	errNeedsConvertFallback = errors.New("in-place qcow2 write requires qemu-img convert fallback")
)

type diskIO interface {
	Size() uint64
	ReadAt(off uint64, buf []byte) error
	WriteAt(off uint64, data []byte) error
	Close() error
}

type rawDisk struct {
	f    *os.File
	size uint64
}

func (r *rawDisk) Size() uint64 { return r.size }

func (r *rawDisk) ReadAt(off uint64, buf []byte) error {
	if off+uint64(len(buf)) > r.size {
		return fmt.Errorf("raw read past end (%d + %d > %d)", off, len(buf), r.size)
	}
	_, err := r.f.ReadAt(buf, int64(off))
	return err
}

func (r *rawDisk) WriteAt(off uint64, data []byte) error {
	if off+uint64(len(data)) > r.size {
		return fmt.Errorf("raw write past end (%d + %d > %d)", off, len(data), r.size)
	}
	_, err := r.f.WriteAt(data, int64(off))
	return err
}

func (r *rawDisk) Close() error { return r.f.Close() }

type qcow2Disk struct {
	f           *os.File
	clusterBits uint32
	size        uint64
	l1          []uint64
}

func openQcow2(f *os.File) (*qcow2Disk, error) {
	var h [48]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return nil, err
	}
	if string(h[:4]) != "QFI\xfb" {
		return nil, fmt.Errorf("not a qcow2 image")
	}
	if binary.BigEndian.Uint64(h[8:16]) != 0 {
		return nil, fmt.Errorf("qcow2 image has a backing file")
	}
	ver := binary.BigEndian.Uint32(h[4:8])
	if ver >= 3 {
		var feat [8]byte
		if _, err := f.ReadAt(feat[:], 72); err != nil {
			return nil, err
		}
		if binary.BigEndian.Uint64(feat[:])&((1<<2)|(1<<4)) != 0 {
			return nil, fmt.Errorf("unsupported qcow2 incompatible features (external data file or extended L2)")
		}
	}
	cbits := binary.BigEndian.Uint32(h[20:24])
	if cbits < 9 || cbits > 21 {
		return nil, fmt.Errorf("unsupported qcow2 cluster_bits=%d", cbits)
	}
	l1Size := binary.BigEndian.Uint32(h[36:40])
	if l1Size > 1<<20 {
		l1Size = 1 << 20
	}
	l1Off := binary.BigEndian.Uint64(h[40:48])
	l1Bytes := make([]byte, int(l1Size)*8)
	if _, err := f.ReadAt(l1Bytes, int64(l1Off)); err != nil {
		return nil, err
	}
	l1 := make([]uint64, l1Size)
	for i := range l1 {
		l1[i] = binary.BigEndian.Uint64(l1Bytes[i*8 : i*8+8])
	}
	return &qcow2Disk{
		f:           f,
		clusterBits: cbits,
		size:        binary.BigEndian.Uint64(h[24:32]),
		l1:          l1,
	}, nil
}

func (q *qcow2Disk) Size() uint64 { return q.size }

func (q *qcow2Disk) lookupCluster(idx uint64) (hostOff uint64, allocated bool, writable bool, err error) {
	perTable := uint64(1) << (q.clusterBits - 3)
	l1Idx := idx / perTable
	if l1Idx >= uint64(len(q.l1)) {
		return 0, false, false, nil
	}
	l1e := q.l1[l1Idx]
	if l1e&qcow2Mask == 0 {
		return 0, false, false, nil
	}
	var ebuf [8]byte
	if _, err := q.f.ReadAt(ebuf[:], int64((l1e&qcow2Mask)+(idx%perTable)*8)); err != nil {
		return 0, false, false, err
	}
	e := binary.BigEndian.Uint64(ebuf[:])
	if e&qcow2Compress != 0 {
		return 0, false, false, fmt.Errorf("compressed qcow2 cluster: %w", errNeedsConvertFallback)
	}
	off := e & qcow2Mask
	if e&1 != 0 || off == 0 {
		return 0, false, false, nil
	}
	// Only write in-place when both L1 and L2 entries have QCOW_OFLAG_COPIED
	// (refcount == 1, no internal snapshot sharing).
	canWrite := (l1e&qcow2Copied != 0) && (e&qcow2Copied != 0)
	return off, true, canWrite, nil
}

func (q *qcow2Disk) ReadAt(off uint64, buf []byte) error {
	if off+uint64(len(buf)) > q.size {
		return fmt.Errorf("qcow2 read past end (%d + %d > %d)", off, len(buf), q.size)
	}
	csize := uint64(1) << q.clusterBits
	done := 0
	for done < len(buf) {
		at := off + uint64(done)
		within := at & (csize - 1)
		n := int(csize - within)
		if rem := len(buf) - done; n > rem {
			n = rem
		}
		hostOff, alloc, _, err := q.lookupCluster(at >> q.clusterBits)
		if err != nil {
			return err
		}
		if alloc {
			if _, err := q.f.ReadAt(buf[done:done+n], int64(hostOff+within)); err != nil {
				return err
			}
		} else {
			clear(buf[done : done+n])
		}
		done += n
	}
	return nil
}

func (q *qcow2Disk) WriteAt(off uint64, data []byte) error {
	if off+uint64(len(data)) > q.size {
		return fmt.Errorf("qcow2 write past end (%d + %d > %d)", off, len(data), q.size)
	}
	csize := uint64(1) << q.clusterBits
	// Pre-validate every touched cluster before writing anything so partial writes never happen.
	type span struct {
		hostOff int64
		slice   []byte
	}
	var spans []span
	done := 0
	for done < len(data) {
		at := off + uint64(done)
		within := at & (csize - 1)
		n := int(csize - within)
		if rem := len(data) - done; n > rem {
			n = rem
		}
		hostOff, alloc, writable, err := q.lookupCluster(at >> q.clusterBits)
		if err != nil {
			return err
		}
		if !alloc || !writable {
			return fmt.Errorf("qcow2 cluster at 0x%x not directly writable: %w", at, errNeedsConvertFallback)
		}
		spans = append(spans, span{hostOff: int64(hostOff + within), slice: data[done : done+n]})
		done += n
	}
	for _, s := range spans {
		if _, err := q.f.WriteAt(s.slice, s.hostOff); err != nil {
			return err
		}
	}
	return nil
}

func (q *qcow2Disk) Close() error { return q.f.Close() }

func openDisk(path string, rw bool) (diskIO, bool, error) {
	flag := os.O_RDONLY
	if rw {
		flag = os.O_RDWR
	}
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return nil, false, err
	}
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if string(magic[:]) == "QFI\xfb" {
		q, err := openQcow2(f)
		if err != nil {
			_ = f.Close()
			return nil, true, err
		}
		return q, true, nil
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	return &rawDisk{f: f, size: uint64(info.Size())}, false, nil
}

func findESPStart(d diskIO) (uint64, error) {
	var hdr [sectorSize]byte
	if err := d.ReadAt(sectorSize, hdr[:]); err != nil {
		return 0, err
	}
	if string(hdr[:8]) != "EFI PART" {
		return 0, fmt.Errorf("image has no GPT header")
	}
	partLBA := binary.LittleEndian.Uint64(hdr[72:80])
	partCount := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entrySize < 128 || entrySize > 4096 {
		return 0, fmt.Errorf("invalid GPT entry size %d", entrySize)
	}
	if partCount > 128 {
		partCount = 128
	}
	table := make([]byte, uint64(partCount)*uint64(entrySize))
	if err := d.ReadAt(partLBA*sectorSize, table); err != nil {
		return 0, err
	}
	for i := uint32(0); i < partCount; i++ {
		e := table[uint64(i)*uint64(entrySize) : uint64(i+1)*uint64(entrySize)]
		if bytes.Equal(e[:16], gptESPTypeGUID[:]) {
			firstLBA := binary.LittleEndian.Uint64(e[32:40])
			return firstLBA * sectorSize, nil
		}
	}
	return 0, fmt.Errorf("GPT has no EFI System Partition")
}

type fat32FS struct {
	disk        diskIO
	fatOffset   uint64
	numFATs     uint64
	fatBytes    uint64
	dataOffset  uint64
	clusterSize uint64
	rootCluster uint32
	maxCluster  uint32
}

type fatEntry struct {
	name         string
	firstCluster uint32
	size         uint32
	dirEntryOff  uint64 // byte offset on disk of this 32-byte short directory entry
}

func openFAT32(d diskIO, espStart uint64) (*fat32FS, error) {
	var bpb [sectorSize]byte
	if err := d.ReadAt(espStart, bpb[:]); err != nil {
		return nil, err
	}
	bps := uint64(binary.LittleEndian.Uint16(bpb[11:13]))
	spc := uint64(bpb[13])
	reserved := uint64(binary.LittleEndian.Uint16(bpb[14:16]))
	numFATs := uint64(bpb[16])
	fat16Sectors := binary.LittleEndian.Uint16(bpb[22:24])
	fat32Sectors := uint64(binary.LittleEndian.Uint32(bpb[36:40]))
	totalSectors := uint64(binary.LittleEndian.Uint32(bpb[32:36]))
	if totalSectors == 0 {
		totalSectors = uint64(binary.LittleEndian.Uint16(bpb[19:21]))
	}
	if bpb[510] != 0x55 || bpb[511] != 0xaa || fat16Sectors != 0 || fat32Sectors == 0 {
		return nil, fmt.Errorf("EFI System Partition is not FAT32")
	}
	if bps < 512 || spc == 0 || numFATs == 0 {
		return nil, fmt.Errorf("invalid FAT32 geometry")
	}
	dataSectors := uint64(0)
	metaSectors := reserved + numFATs*fat32Sectors
	if totalSectors > metaSectors {
		dataSectors = totalSectors - metaSectors
	}
	maxCluster := uint32(2 + dataSectors/spc - 1)
	if fatEntries := uint32((fat32Sectors * bps) / 4); fatEntries > 2 && maxCluster >= fatEntries {
		maxCluster = fatEntries - 1
	}
	return &fat32FS{
		disk:        d,
		fatOffset:   espStart + reserved*bps,
		numFATs:     numFATs,
		fatBytes:    fat32Sectors * bps,
		dataOffset:  espStart + metaSectors*bps,
		clusterSize: spc * bps,
		rootCluster: binary.LittleEndian.Uint32(bpb[44:48]),
		maxCluster:  maxCluster,
	}, nil
}

func (f *fat32FS) clusterOffset(c uint32) uint64 {
	return f.dataOffset + uint64(c-2)*f.clusterSize
}

func (f *fat32FS) readFAT(c uint32) (uint32, error) {
	var b [4]byte
	if err := f.disk.ReadAt(f.fatOffset+uint64(c)*4, b[:]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(b[:]) & 0x0fffffff, nil
}

func (f *fat32FS) writeFAT(c uint32, val uint32) error {
	var cur [4]byte
	if err := f.disk.ReadAt(f.fatOffset+uint64(c)*4, cur[:]); err != nil {
		return err
	}
	preservedTop := binary.LittleEndian.Uint32(cur[:]) & 0xf0000000
	var out [4]byte
	binary.LittleEndian.PutUint32(out[:], preservedTop|(val&0x0fffffff))
	for i := uint64(0); i < f.numFATs; i++ {
		if err := f.disk.WriteAt(f.fatOffset+i*f.fatBytes+uint64(c)*4, out[:]); err != nil {
			return err
		}
	}
	return nil
}

func (f *fat32FS) clusterChain(first uint32) ([]uint32, error) {
	var chain []uint32
	seen := make(map[uint32]bool)
	c := first
	maxClusters := int(maxReadBytes/f.clusterSize) + 2
	for c >= 2 && c < fatEOC && len(chain) < maxClusters {
		if seen[c] {
			return nil, fmt.Errorf("FAT32 cluster loop at %d", c)
		}
		seen[c] = true
		chain = append(chain, c)
		next, err := f.readFAT(c)
		if err != nil {
			return nil, err
		}
		c = next
	}
	return chain, nil
}

func decodeLFNPart(entry []byte) []uint16 {
	u := make([]uint16, 0, 13)
	for _, off := range []int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30} {
		v := binary.LittleEndian.Uint16(entry[off : off+2])
		if v == 0x0000 || v == 0xffff {
			break
		}
		u = append(u, v)
	}
	return u
}

func decodeShortName(entry []byte) string {
	base := strings.TrimRight(string(entry[0:8]), " ")
	ext := strings.TrimRight(string(entry[8:11]), " ")
	if ext != "" {
		return base + "." + ext
	}
	return base
}

func (f *fat32FS) findInDir(dirCluster uint32, want string) (*fatEntry, error) {
	chain, err := f.clusterChain(dirCluster)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, f.clusterSize)
	var lfnParts [][]uint16
	for _, c := range chain {
		cOff := f.clusterOffset(c)
		if err := f.disk.ReadAt(cOff, buf); err != nil {
			return nil, err
		}
		for pos := 0; pos+32 <= len(buf); pos += 32 {
			e := buf[pos : pos+32]
			if e[0] == 0x00 {
				return nil, nil
			}
			if e[0] == 0xe5 {
				lfnParts = nil
				continue
			}
			attr := e[11]
			if attr == 0x0f {
				lfnParts = append(lfnParts, decodeLFNPart(e))
				continue
			}
			if attr&0x08 != 0 { // volume label
				lfnParts = nil
				continue
			}
			shortName := decodeShortName(e)
			longName := ""
			if len(lfnParts) > 0 {
				var all []uint16
				for i := len(lfnParts) - 1; i >= 0; i-- {
					all = append(all, lfnParts[i]...)
				}
				longName = string(utf16.Decode(all))
				lfnParts = nil
			}
			if strings.EqualFold(longName, want) || strings.EqualFold(shortName, want) {
				cl := (uint32(binary.LittleEndian.Uint16(e[20:22])) << 16) | uint32(binary.LittleEndian.Uint16(e[26:28]))
				sz := binary.LittleEndian.Uint32(e[28:32])
				name := longName
				if name == "" {
					name = shortName
				}
				return &fatEntry{
					name:         name,
					firstCluster: cl,
					size:         sz,
					dirEntryOff:  cOff + uint64(pos),
				}, nil
			}
		}
	}
	return nil, nil
}

func (f *fat32FS) findPath(path string) (*fatEntry, error) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	cur := f.rootCluster
	for i, part := range parts {
		e, err := f.findInDir(cur, part)
		if err != nil {
			return nil, err
		}
		if e == nil {
			return nil, nil
		}
		if i == len(parts)-1 {
			return e, nil
		}
		cur = e.firstCluster
	}
	return nil, nil
}

func (f *fat32FS) readFile(path string) ([]byte, *fatEntry, error) {
	e, err := f.findPath(path)
	if err != nil {
		return nil, nil, err
	}
	if e == nil {
		return nil, nil, fmt.Errorf("%s not found on EFI partition", path)
	}
	if uint64(e.size) > maxReadBytes {
		return nil, nil, fmt.Errorf("%s is too large (%d bytes)", path, e.size)
	}
	chain, err := f.clusterChain(e.firstCluster)
	if err != nil {
		return nil, nil, err
	}
	out := make([]byte, 0, e.size)
	buf := make([]byte, f.clusterSize)
	rem := uint64(e.size)
	for _, c := range chain {
		if rem == 0 {
			break
		}
		if err := f.disk.ReadAt(f.clusterOffset(c), buf); err != nil {
			return nil, nil, err
		}
		take := f.clusterSize
		if take > rem {
			take = rem
		}
		out = append(out, buf[:take]...)
		rem -= take
	}
	if uint32(len(out)) != e.size {
		return nil, nil, fmt.Errorf("%s truncated (%d != %d)", path, len(out), e.size)
	}
	return out, e, nil
}

func (f *fat32FS) findFreeCluster(after uint32) (uint32, error) {
	start := after + 1
	if start < 2 || start > f.maxCluster {
		start = 2
	}
	for c := start; c <= f.maxCluster; c++ {
		v, err := f.readFAT(c)
		if err != nil {
			return 0, err
		}
		if v == 0 {
			return c, nil
		}
	}
	for c := uint32(2); c < start; c++ {
		v, err := f.readFAT(c)
		if err != nil {
			return 0, err
		}
		if v == 0 {
			return c, nil
		}
	}
	return 0, fmt.Errorf("no free FAT32 clusters on EFI partition")
}

func (f *fat32FS) writeFile(e *fatEntry, data []byte, allowAlloc bool) error {
	chain, err := f.clusterChain(e.firstCluster)
	if err != nil {
		return err
	}
	needed := (uint64(len(data)) + f.clusterSize - 1) / f.clusterSize
	if needed == 0 {
		needed = 1
	}
	if needed > uint64(len(chain)) {
		if !allowAlloc {
			return fmt.Errorf("config.plist grew past existing cluster chain (%d > %d clusters): %w", needed, len(chain), errNeedsConvertFallback)
		}
		last := chain[len(chain)-1]
		for uint64(len(chain)) < needed {
			nextC, err := f.findFreeCluster(last)
			if err != nil {
				return err
			}
			if err := f.writeFAT(last, nextC); err != nil {
				return err
			}
			if err := f.writeFAT(nextC, 0x0fffffff); err != nil {
				return err
			}
			chain = append(chain, nextC)
			last = nextC
		}
	}

	// Write payload across clusters, zero-padding the slack in the final cluster.
	cBuf := make([]byte, f.clusterSize)
	for i := uint64(0); i < needed; i++ {
		start := i * f.clusterSize
		end := start + f.clusterSize
		if end > uint64(len(data)) {
			end = uint64(len(data))
		}
		clear(cBuf)
		copy(cBuf, data[start:end])
		if err := f.disk.WriteAt(f.clusterOffset(chain[i]), cBuf); err != nil {
			return err
		}
	}

	// If the file shrank to fewer clusters, free the trailing clusters when allocating is allowed.
	if allowAlloc && uint64(len(chain)) > needed {
		if err := f.writeFAT(chain[needed-1], 0x0fffffff); err != nil {
			return err
		}
		for i := needed; i < uint64(len(chain)); i++ {
			if err := f.writeFAT(chain[i], 0); err != nil {
				return err
			}
		}
	}

	// Update 4-byte file size in the 32-byte FAT32 directory entry.
	var szBuf [4]byte
	binary.LittleEndian.PutUint32(szBuf[:], uint32(len(data)))
	return f.disk.WriteAt(e.dirEntryOff+28, szBuf[:])
}

// ReadConfigPlist reads EFI/OC/config.plist from an OpenCore qcow2 or raw image.
func ReadConfigPlist(imagePath string) ([]byte, error) {
	d, _, err := openDisk(imagePath, false)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	esp, err := findESPStart(d)
	if err != nil {
		return nil, err
	}
	fs, err := openFAT32(d, esp)
	if err != nil {
		return nil, err
	}
	data, _, err := fs.readFile("EFI/OC/config.plist")
	return data, err
}

// ReadImagePrevLang reads the current NVRAM prev-lang:kbd from an OpenCore image.
func ReadImagePrevLang(imagePath string) (string, error) {
	cfg, err := ReadConfigPlist(imagePath)
	if err != nil {
		return "", err
	}
	lang, ok := ReadPrevLang(cfg)
	if !ok {
		return "", nil
	}
	return lang, nil
}

type plistPatcher func(orig []byte) (patched []byte, changed bool, err error)

func patchImageDirectWith(imagePath string, fn plistPatcher) (changed bool, err error) {
	d, isQcow2, err := openDisk(imagePath, true)
	if err != nil {
		return false, err
	}
	defer d.Close()

	esp, err := findESPStart(d)
	if err != nil {
		return false, err
	}
	fs, err := openFAT32(d, esp)
	if err != nil {
		return false, err
	}
	orig, entry, err := fs.readFile("EFI/OC/config.plist")
	if err != nil {
		return false, err
	}
	patched, changed, err := fn(orig)
	if err != nil || !changed {
		return false, err
	}
	if err := fs.writeFile(entry, patched, !isQcow2); err != nil {
		return false, err
	}
	return true, nil
}

func patchImageConfigPlist(ctx context.Context, imagePath, qemuImgPath string, env []string, fn plistPatcher) (bool, error) {
	changed, err := patchImageDirectWith(imagePath, fn)
	if err == nil {
		return changed, nil
	}
	if !errors.Is(err, errNeedsConvertFallback) || strings.TrimSpace(qemuImgPath) == "" {
		return false, err
	}
	return patchQcow2ViaRawWith(ctx, imagePath, qemuImgPath, env, fn)
}

// PatchImagePrevLang updates NVRAM > Add > 7C436110-... > prev-lang:kbd inside
// imagePath (opencore.qcow2 or opencore.img). Fast in-place pure-Go patching is
// used whenever clusters are directly writable; if a qcow2 image needs cluster
// allocation or decompression and qemuImgPath is provided, it safely falls back
// to an atomic qemu-img raw round-trip.
func PatchImagePrevLang(ctx context.Context, imagePath, lang, qemuImgPath string, env []string) (bool, error) {
	norm, err := NormalizeGuestLang(lang)
	if err != nil {
		return false, err
	}
	if norm == "" {
		return false, nil
	}
	return patchImageConfigPlist(ctx, imagePath, qemuImgPath, env, func(orig []byte) ([]byte, bool, error) {
		if cur, ok := ReadPrevLang(orig); ok && cur == norm {
			return nil, false, nil
		}
		patched, err := PatchPrevLang(orig, norm)
		if err != nil {
			return nil, false, err
		}
		return patched, true, nil
	})
}

func patchQcow2ViaRawWith(ctx context.Context, qcow2Path, qemuImgPath string, env []string, fn plistPatcher) (bool, error) {
	dir := filepath.Dir(qcow2Path)
	rawTmp := filepath.Join(dir, ".opencore-patch.raw.tmp")
	qcowTmp := filepath.Join(dir, ".opencore-patch.qcow2.tmp")
	defer os.Remove(rawTmp)
	defer os.Remove(qcowTmp)

	if err := runQemuImg(ctx, qemuImgPath, env, "convert", "-f", "qcow2", "-O", "raw", qcow2Path, rawTmp); err != nil {
		return false, fmt.Errorf("convert opencore to raw: %w", err)
	}
	changed, err := patchImageDirectWith(rawTmp, fn)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	if err := runQemuImg(ctx, qemuImgPath, env, "convert", "-f", "raw", "-O", "qcow2", rawTmp, qcowTmp); err != nil {
		return false, fmt.Errorf("convert patched opencore back to qcow2: %w", err)
	}
	if err := os.Rename(qcowTmp, qcow2Path); err != nil {
		// On Windows os.Rename fails if destination already exists; swap via backup.
		bak := qcow2Path + ".patch.bak"
		_ = os.Remove(bak)
		if berr := os.Rename(qcow2Path, bak); berr != nil {
			return false, fmt.Errorf("replace opencore image: %w", berr)
		}
		if rerr := os.Rename(qcowTmp, qcow2Path); rerr != nil {
			if rbErr := os.Rename(bak, qcow2Path); rbErr != nil {
				return false, fmt.Errorf("replace opencore image: %w (rollback from %s also failed: %v)", rerr, bak, rbErr)
			}
			return false, fmt.Errorf("replace opencore image: %w", rerr)
		}
		_ = os.Remove(bak)
	}
	return true, nil
}

func runQemuImg(ctx context.Context, qemuImgPath string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, qemuImgPath, args...)
	host.HideConsole(cmd)
	if len(env) > 0 {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("qemu-img %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
