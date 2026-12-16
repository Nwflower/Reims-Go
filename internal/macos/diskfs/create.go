package diskfs

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	defaultPartStartLBA = uint64(2048)
	defaultReservedSec  = uint64(32)
	defaultNumFATs      = uint64(2)
	defaultGPTEntries   = uint64(128)
	defaultGPTEntrySize = uint64(128)
)

type buildNode struct {
	name         string
	isDir        bool
	size         uint32
	srcPath      string
	children     []*buildNode
	sfn11        [11]byte
	needsLFN     bool
	startCluster uint32
	clusters     uint32
}

// BuildGPTFAT32 packages srcDir into a GPT-partitioned FAT32 ESP disk image at
// outImg without external mkfs tools or administrator privileges.
func BuildGPTFAT32(srcDir, outImg, volumeLabel string, minBytes int64) error {
	info, err := os.Stat(srcDir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("source path is not a directory: %s", srcDir)
	}
	root, err := scanBuildTree(srcDir)
	if err != nil {
		return err
	}
	assignBuildSFNs(root)

	spc := uint64(8) // 4096-byte clusters
	clusterBytes := spc * SectorSize
	label11 := formatVolumeLabel(volumeLabel)

	allocOnce := func() (uint32, error) {
		next := uint32(2)
		if err := assignBuildClusters(root, clusterBytes, &next, true); err != nil {
			return 0, err
		}
		return next - 2, nil
	}
	usedClusters, err := allocOnce()
	if err != nil {
		return err
	}
	if usedClusters == 0 {
		usedClusters = 1
	}

	// Size partition large enough for FAT32 (>65525 clusters avoids FAT16 ambiguity).
	minClusters := uint64(66000)
	if minBytes > 0 {
		if want := (uint64(minBytes) + clusterBytes - 1) / clusterBytes; want > minClusters {
			minClusters = want
		}
	}
	if want := uint64(usedClusters) + 1024; want > minClusters {
		minClusters = want
	}
	// Align data cluster count so FAT size settles stably.
	dataClusters := minClusters
	var fatSectors uint64
	for range 4 {
		fatBytes := (dataClusters + 2) * 4
		fatSectors = (fatBytes + SectorSize - 1) / SectorSize
		if minBytes > 0 {
			minSec := (uint64(minBytes) + SectorSize - 1) / SectorSize
			availData := int64(minSec) - int64(defaultReservedSec+defaultNumFATs*fatSectors)
			if availData > 0 {
				dc := uint64(availData) / spc
				if dc >= dataClusters {
					dataClusters = dc
				}
			}
		}
	}
	partSectors := defaultReservedSec + defaultNumFATs*fatSectors + dataClusters*spc
	partStart := defaultPartStartLBA
	partLast := partStart + partSectors - 1
	backupEntrySectors := (defaultGPTEntries*defaultGPTEntrySize + SectorSize - 1) / SectorSize
	totalSectors := partLast + 1 + backupEntrySectors + 1 // +1 backup GPT header

	if err := os.MkdirAll(filepath.Dir(outImg), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(outImg), ".diskfs-gpt-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	totalBytes := int64(totalSectors * SectorSize)
	if err := tmp.Truncate(totalBytes); err != nil {
		return err
	}

	if err := writeGPTAndPMBR(tmp, totalSectors, partStart, partLast, volumeLabel); err != nil {
		return err
	}
	partOff := int64(partStart * SectorSize)
	if err := writeFAT32Header(tmp, partOff, partSectors, fatSectors, spc, label11, dataClusters); err != nil {
		return err
	}
	fatBytes := fatSectors * SectorSize
	fat := buildFATTable(root, fatBytes, dataClusters)
	for fIdx := range defaultNumFATs {
		off := partOff + int64(defaultReservedSec*SectorSize+fIdx*fatBytes)
		if _, err := tmp.WriteAt(fat, off); err != nil {
			return err
		}
	}
	dataOff := partOff + int64((defaultReservedSec+defaultNumFATs*fatSectors)*SectorSize)
	if err := writeBuildTree(tmp, root, 0, dataOff, clusterBytes, label11, true); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := atomicfile.ReplaceFile(tmpPath, outImg); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func scanBuildTree(rootDir string) (*buildNode, error) {
	node := &buildNode{isDir: true}
	var walk func(abs string, parent *buildNode) error
	walk = func(abs string, parent *buildNode) error {
		entries, err := os.ReadDir(abs)
		if err != nil {
			return err
		}
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name()))
		})
		for _, e := range entries {
			childPath := filepath.Join(abs, e.Name())
			if e.IsDir() {
				ch := &buildNode{name: e.Name(), isDir: true}
				parent.children = append(parent.children, ch)
				if err := walk(childPath, ch); err != nil {
					return err
				}
			} else if e.Type().IsRegular() {
				info, err := e.Info()
				if err != nil {
					return err
				}
				if info.Size() > int64(^uint32(0)) {
					return fmt.Errorf("file %s exceeds 4 GiB FAT32 limit", e.Name())
				}
				parent.children = append(parent.children, &buildNode{
					name:    e.Name(),
					size:    uint32(info.Size()),
					srcPath: childPath,
				})
			}
		}
		return nil
	}
	return node, walk(rootDir, node)
}

func formatVolumeLabel(label string) [11]byte {
	var out [11]byte
	for i := range out {
		out[i] = ' '
	}
	clean := strings.ToUpper(strings.TrimSpace(label))
	if clean == "" {
		clean = "EFI"
	}
	copy(out[:], clean)
	return out
}

func isValidSFNChar(ch byte) bool {
	return (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || strings.ContainsRune("$%'-_@~`!(){}^#&", rune(ch))
}

func sanitizeSFNPart(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == ' ' {
			continue
		}
		if ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		if isValidSFNChar(ch) {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func makeBuildSFN(name string, used map[[11]byte]bool) ([11]byte, bool) {
	base, ext := name, ""
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		base, ext = name[:dot], name[dot+1:]
	}
	sBase := sanitizeSFNPart(base)
	sExt := sanitizeSFNPart(ext)
	if len(sExt) > 3 {
		sExt = sExt[:3]
	}
	exact83 := len(base) > 0 && len(base) <= 8 && len(ext) <= 3 &&
		base == sBase && ext == sExt && name == strings.ToUpper(name)
	candBase := sBase
	if candBase == "" {
		candBase = "FILE"
	}
	if len(candBase) > 8 {
		candBase = candBase[:8]
	}
	pack := func(b, e string) [11]byte {
		var out [11]byte
		for i := range out {
			out[i] = ' '
		}
		copy(out[:8], b)
		copy(out[8:11], e)
		return out
	}
	cand := pack(candBase, sExt)
	if !used[cand] {
		used[cand] = true
		return cand, !exact83
	}
	for idx := 1; idx < 999999; idx++ {
		suffix := fmt.Sprintf("~%d", idx)
		prefix := sBase
		if prefix == "" {
			prefix = "FILE"
		}
		if len(prefix) > 8-len(suffix) {
			prefix = prefix[:8-len(suffix)]
		}
		cand = pack(prefix+suffix, sExt)
		if !used[cand] {
			used[cand] = true
			return cand, true
		}
	}
	return cand, true
}

func assignBuildSFNs(node *buildNode) {
	used := map[[11]byte]bool{}
	for _, ch := range node.children {
		ch.sfn11, ch.needsLFN = makeBuildSFN(ch.name, used)
		if ch.isDir {
			assignBuildSFNs(ch)
		}
	}
}

func lfnCodeUnits(name string) []uint16 {
	u16 := utf16.Encode([]rune(name))
	if len(u16) == 0 || len(u16)%13 != 0 {
		u16 = append(u16, 0x0000)
		for len(u16)%13 != 0 {
			u16 = append(u16, 0xFFFF)
		}
	}
	return u16
}

func lfnEntryCount(name string) uint64 {
	return uint64(len(lfnCodeUnits(name)) / 13)
}

func dirEntryCount(node *buildNode, isRoot bool) uint64 {
	count := uint64(2) // '.' + '..'
	if isRoot {
		count = 1 // volume label
	}
	for _, ch := range node.children {
		if ch.needsLFN {
			count += lfnEntryCount(ch.name)
		}
		count++
	}
	return count + 1 // end marker
}

func assignBuildClusters(node *buildNode, clusterBytes uint64, nextCluster *uint32, isRoot bool) error {
	if node.isDir {
		dirBytes := dirEntryCount(node, isRoot) * 32
		clusters := uint32((dirBytes + clusterBytes - 1) / clusterBytes)
		if clusters == 0 {
			clusters = 1
		}
		node.startCluster = *nextCluster
		node.clusters = clusters
		*nextCluster += clusters
		for _, ch := range node.children {
			if err := assignBuildClusters(ch, clusterBytes, nextCluster, false); err != nil {
				return err
			}
		}
		return nil
	}
	if node.size == 0 {
		node.startCluster = 0
		node.clusters = 0
		return nil
	}
	clusters := uint32((uint64(node.size) + clusterBytes - 1) / clusterBytes)
	node.startCluster = *nextCluster
	node.clusters = clusters
	*nextCluster += clusters
	return nil
}

func buildFATTable(root *buildNode, fatBytes, dataClusters uint64) []byte {
	fat := make([]byte, fatBytes)
	binary.LittleEndian.PutUint32(fat[0:4], 0x0FFFFFF8)
	binary.LittleEndian.PutUint32(fat[4:8], 0x0FFFFFFF)
	var mark func(*buildNode)
	mark = func(n *buildNode) {
		if n.startCluster >= 2 && n.clusters > 0 {
			for i := uint32(0); i < n.clusters; i++ {
				c := uint64(n.startCluster + i)
				if c >= dataClusters+2 {
					break
				}
				val := FATEOC
				if i+1 < n.clusters {
					val = n.startCluster + i + 1
				}
				binary.LittleEndian.PutUint32(fat[c*4:c*4+4], val)
			}
		}
		for _, ch := range n.children {
			mark(ch)
		}
	}
	mark(root)
	return fat
}

func writeGPTAndPMBR(f *os.File, totalSectors, partStart, partLast uint64, label string) error {
	var mbr [SectorSize]byte
	// Partition 1: protective GPT 0xEE
	p := mbr[446:]
	p[1], p[2], p[3] = 0x00, 0x02, 0x00
	p[4] = 0xEE
	p[5], p[6], p[7] = 0xFF, 0xFF, 0xFF
	binary.LittleEndian.PutUint32(p[8:12], 1)
	lbaCount := uint32(min(totalSectors-1, uint64(0xFFFFFFFF)))
	binary.LittleEndian.PutUint32(p[12:16], lbaCount)
	mbr[510], mbr[511] = 0x55, 0xAA
	if _, err := f.WriteAt(mbr[:], 0); err != nil {
		return err
	}

	var diskGUID, partGUID [16]byte
	_, _ = rand.Read(diskGUID[:])
	_, _ = rand.Read(partGUID[:])
	diskGUID[6] = (diskGUID[6] & 0x0f) | 0x40
	diskGUID[8] = (diskGUID[8] & 0x3f) | 0x80
	partGUID[6] = (partGUID[6] & 0x0f) | 0x40
	partGUID[8] = (partGUID[8] & 0x3f) | 0x80

	entriesBytes := make([]byte, defaultGPTEntries*defaultGPTEntrySize)
	copy(entriesBytes[0:16], ESPTypeGUID[:])
	copy(entriesBytes[16:32], partGUID[:])
	binary.LittleEndian.PutUint64(entriesBytes[32:40], partStart)
	binary.LittleEndian.PutUint64(entriesBytes[40:48], partLast)
	partName := label
	if strings.TrimSpace(partName) == "" {
		partName = "EFI System Partition"
	}
	nameU16 := utf16.Encode([]rune(partName))
	for i := 0; i < len(nameU16) && i < 36; i++ {
		binary.LittleEndian.PutUint16(entriesBytes[56+i*2:58+i*2], nameU16[i])
	}
	entriesCRC := crc32.ChecksumIEEE(entriesBytes)
	backupEntriesLBA := partLast + 1
	backupHdrLBA := totalSectors - 1
	firstUsableLBA := defaultGPTEntries*defaultGPTEntrySize/SectorSize + 2

	makeHeader := func(myLBA, altLBA, tableLBA uint64) []byte {
		var hdr [SectorSize]byte
		copy(hdr[0:8], "EFI PART")
		binary.LittleEndian.PutUint32(hdr[8:12], 0x00010000)
		binary.LittleEndian.PutUint32(hdr[12:16], 92)
		binary.LittleEndian.PutUint64(hdr[24:32], myLBA)
		binary.LittleEndian.PutUint64(hdr[32:40], altLBA)
		binary.LittleEndian.PutUint64(hdr[40:48], firstUsableLBA)
		binary.LittleEndian.PutUint64(hdr[48:56], partLast)
		copy(hdr[56:72], diskGUID[:])
		binary.LittleEndian.PutUint64(hdr[72:80], tableLBA)
		binary.LittleEndian.PutUint32(hdr[80:84], uint32(defaultGPTEntries))
		binary.LittleEndian.PutUint32(hdr[84:88], uint32(defaultGPTEntrySize))
		binary.LittleEndian.PutUint32(hdr[88:92], entriesCRC)
		hdrCRC := crc32.ChecksumIEEE(hdr[:92])
		binary.LittleEndian.PutUint32(hdr[16:20], hdrCRC)
		return hdr[:]
	}

	if _, err := f.WriteAt(makeHeader(1, backupHdrLBA, 2), SectorSize); err != nil {
		return err
	}
	if _, err := f.WriteAt(entriesBytes, 2*SectorSize); err != nil {
		return err
	}
	if _, err := f.WriteAt(entriesBytes, int64(backupEntriesLBA*SectorSize)); err != nil {
		return err
	}
	_, err := f.WriteAt(makeHeader(backupHdrLBA, 1, backupEntriesLBA), int64(backupHdrLBA*SectorSize))
	return err
}

func writeFAT32Header(f *os.File, partOff int64, partSectors, fatSectors, spc uint64, label11 [11]byte, dataClusters uint64) error {
	var bpb [SectorSize]byte
	bpb[0], bpb[1], bpb[2] = 0xEB, 0x58, 0x90
	copy(bpb[3:11], "MSDOS5.0")
	binary.LittleEndian.PutUint16(bpb[11:13], SectorSize)
	bpb[13] = byte(spc)
	binary.LittleEndian.PutUint16(bpb[14:16], uint16(defaultReservedSec))
	bpb[16] = byte(defaultNumFATs)
	bpb[21] = 0xF8
	binary.LittleEndian.PutUint16(bpb[24:26], 63)
	binary.LittleEndian.PutUint16(bpb[26:28], 255)
	binary.LittleEndian.PutUint32(bpb[28:32], uint32(defaultPartStartLBA))
	binary.LittleEndian.PutUint32(bpb[32:36], uint32(partSectors))
	binary.LittleEndian.PutUint32(bpb[36:40], uint32(fatSectors))
	binary.LittleEndian.PutUint32(bpb[44:48], 2) // root cluster
	binary.LittleEndian.PutUint16(bpb[48:50], 1) // FSInfo
	binary.LittleEndian.PutUint16(bpb[50:52], 6) // backup boot sector
	bpb[64] = 0x80
	bpb[66] = 0x29
	var volID [4]byte
	_, _ = rand.Read(volID[:])
	copy(bpb[67:71], volID[:])
	copy(bpb[71:82], label11[:])
	copy(bpb[82:90], "FAT32   ")
	bpb[510], bpb[511] = 0x55, 0xAA

	var fsi [SectorSize]byte
	binary.LittleEndian.PutUint32(fsi[0:4], 0x41615252)
	binary.LittleEndian.PutUint32(fsi[484:488], 0x61417272)
	binary.LittleEndian.PutUint32(fsi[488:492], uint32(dataClusters))
	binary.LittleEndian.PutUint32(fsi[492:496], 0xFFFFFFFF)
	binary.LittleEndian.PutUint16(fsi[510:512], 0xAA55)

	for _, pair := range []struct {
		sec  int64
		data []byte
	}{
		{0, bpb[:]},
		{1, fsi[:]},
		{6, bpb[:]},
		{7, fsi[:]},
	} {
		if _, err := f.WriteAt(pair.data, partOff+pair.sec*SectorSize); err != nil {
			return err
		}
	}
	return nil
}

func sfnChecksum(sfn [11]byte) byte {
	var sum byte
	for _, b := range sfn {
		sum = ((sum & 1) << 7) + (sum >> 1) + b
	}
	return sum
}

func packLFNEntries(name string, sfn [11]byte) []byte {
	chk := sfnChecksum(sfn)
	u16 := lfnCodeUnits(name)
	chunks := len(u16) / 13
	var out []byte
	for idx := chunks; idx >= 1; idx-- {
		seq := byte(idx)
		if idx == chunks {
			seq |= 0x40
		}
		part := u16[(idx-1)*13 : idx*13]
		var rec [32]byte
		rec[0] = seq
		for j := 0; j < 5; j++ {
			binary.LittleEndian.PutUint16(rec[1+j*2:3+j*2], part[j])
		}
		rec[11] = 0x0F
		rec[13] = chk
		for j := 0; j < 6; j++ {
			binary.LittleEndian.PutUint16(rec[14+j*2:16+j*2], part[5+j])
		}
		for j := 0; j < 2; j++ {
			binary.LittleEndian.PutUint16(rec[28+j*2:30+j*2], part[11+j])
		}
		out = append(out, rec[:]...)
	}
	return out
}

func packSFNEntry(sfn [11]byte, attr byte, cluster, size uint32) [32]byte {
	var rec [32]byte
	copy(rec[0:11], sfn[:])
	rec[11] = attr
	binary.LittleEndian.PutUint16(rec[20:22], uint16(cluster>>16))
	binary.LittleEndian.PutUint16(rec[26:28], uint16(cluster&0xFFFF))
	binary.LittleEndian.PutUint32(rec[28:32], size)
	return rec
}

func writeBuildTree(f *os.File, node *buildNode, parentCluster uint32, dataOff int64, clusterBytes uint64, label11 [11]byte, isRoot bool) error {
	if !node.isDir {
		if node.size == 0 {
			return nil
		}
		src, err := os.Open(node.srcPath)
		if err != nil {
			return err
		}
		defer src.Close()
		off := dataOff + int64(uint64(node.startCluster-2)*clusterBytes)
		buf := make([]byte, 1<<20)
		for {
			n, rerr := src.Read(buf)
			if n > 0 {
				if _, werr := f.WriteAt(buf[:n], off); werr != nil {
					return werr
				}
				off += int64(n)
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				return rerr
			}
		}
		return nil
	}

	var dirBuf []byte
	if isRoot {
		rec := packSFNEntry(label11, 0x08, 0, 0)
		dirBuf = append(dirBuf, rec[:]...)
	} else {
		var dot11, dotdot11 [11]byte
		for i := range dot11 {
			dot11[i], dotdot11[i] = ' ', ' '
		}
		dot11[0] = '.'
		dotdot11[0], dotdot11[1] = '.', '.'
		pClus := parentCluster
		if parentCluster == 2 {
			pClus = 0
		}
		d1 := packSFNEntry(dot11, 0x10, node.startCluster, 0)
		d2 := packSFNEntry(dotdot11, 0x10, pClus, 0)
		dirBuf = append(dirBuf, d1[:]...)
		dirBuf = append(dirBuf, d2[:]...)
	}

	for _, ch := range node.children {
		if ch.needsLFN {
			dirBuf = append(dirBuf, packLFNEntries(ch.name, ch.sfn11)...)
		}
		attr := byte(0x20)
		if ch.isDir {
			attr = 0x10
		}
		rec := packSFNEntry(ch.sfn11, attr, ch.startCluster, ch.size)
		dirBuf = append(dirBuf, rec[:]...)
	}
	dirBuf = append(dirBuf, make([]byte, 32)...) // end marker
	paddedLen := int(uint64(node.clusters) * clusterBytes)
	if len(dirBuf) > paddedLen {
		return fmt.Errorf("FAT32 directory %q encoded %d bytes exceeding allocated %d bytes", node.name, len(dirBuf), paddedLen)
	}
	if len(dirBuf) < paddedLen {
		dirBuf = append(dirBuf, make([]byte, paddedLen-len(dirBuf))...)
	}
	dirOff := dataOff + int64(uint64(node.startCluster-2)*clusterBytes)
	if _, err := f.WriteAt(dirBuf, dirOff); err != nil {
		return err
	}
	for _, ch := range node.children {
		if err := writeBuildTree(f, ch, node.startCluster, dataOff, clusterBytes, label11, false); err != nil {
			return err
		}
	}
	return nil
}
