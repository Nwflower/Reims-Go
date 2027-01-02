package diskfs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	fatReservedSecs  = uint32(32)
	fatNumCopies     = uint32(2)
	fatAttrVolumeID  = byte(0x08)
	fatAttrLongName  = byte(0x0f)
	fatAttrDirectory = byte(0x10)
	fatAttrArchive   = byte(0x20)
	fatEOCValue      = uint32(0x0fffffff)
)

var lfnCharOffsets = [13]int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30}

func splitFATPath(raw string) ([]string, error) {
	norm := strings.Trim(strings.ReplaceAll(raw, "\\", "/"), "/")
	if norm == "" {
		return nil, fmt.Errorf("empty ESP path")
	}
	segs := strings.Split(norm, "/")
	parts := make([]string, 0, len(segs))
	for _, seg := range segs {
		if seg == "" {
			continue
		}
		if err := validateFATName(seg); err != nil {
			return nil, fmt.Errorf("invalid path %q: %w", raw, err)
		}
		parts = append(parts, seg)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("empty ESP path")
	}
	return parts, nil
}

func validateFATName(name string) error {
	if name == "" || len(name) > 255 || name == "." || name == ".." {
		return fmt.Errorf("bad FAT32 filename %q", name)
	}
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return fmt.Errorf("illegal FAT32 character %q in %q", r, name)
		}
	}
	return nil
}

func (d *fatDirNode) insert(parts []string, isDir bool, data []byte) error {
	head := parts[0]
	rest := parts[1:]
	idx := -1
	for i := range d.entries {
		if strings.EqualFold(d.entries[i].name, head) {
			idx = i
			break
		}
	}
	if len(rest) == 0 {
		if idx >= 0 {
			if isDir && d.entries[idx].isDir {
				return nil
			}
			return fmt.Errorf("duplicate FAT32 entry %q", head)
		}
		if isDir {
			d.entries = append(d.entries, fatTreeEntry{name: head, isDir: true, dir: &fatDirNode{}})
		} else {
			d.entries = append(d.entries, fatTreeEntry{name: head, isDir: false, data: data})
		}
		return nil
	}
	if idx >= 0 {
		if !d.entries[idx].isDir {
			return fmt.Errorf("%q is both a file and a directory", head)
		}
		return d.entries[idx].dir.insert(rest, isDir, data)
	}
	child := &fatDirNode{}
	if err := child.insert(rest, isDir, data); err != nil {
		return err
	}
	d.entries = append(d.entries, fatTreeEntry{name: head, isDir: true, dir: child})
	return nil
}

func sectorsPerClusterForVolume(totalSectors uint32) uint32 {
	switch {
	case totalSectors <= 532480:
		return 1
	case totalSectors <= 16777216:
		return 8
	case totalSectors <= 33554432:
		return 16
	case totalSectors <= 67108864:
		return 32
	default:
		return 64
	}
}

type fatLayoutState struct {
	clusterBytes uint64
	clusters     uint32
	fat          []uint32
	nextCluster  uint32
	writes       []clusterWrite
	label        string
	dosDate      uint16
	dosTime      uint16
}

type clusterWrite struct {
	cluster uint32
	data    []byte
}

func (s *fatLayoutState) alloc(byteLen uint64) (uint32, error) {
	n := (byteLen + s.clusterBytes - 1) / s.clusterBytes
	if n == 0 {
		n = 1
	}
	if uint64(s.nextCluster)+n > uint64(s.clusters)+2 {
		return 0, fmt.Errorf("files exceed FAT32 ESP capacity")
	}
	first := s.nextCluster
	for i := uint32(0); i < uint32(n); i++ {
		c := first + i
		if i+1 == uint32(n) {
			s.fat[c] = fatEOCValue
		} else {
			s.fat[c] = c + 1
		}
	}
	s.nextCluster += uint32(n)
	return first, nil
}

func buildFAT32Volume(volBytes uint64, hiddenSectors uint32, label string, serial uint32, root *fatDirNode, dt [2]uint16) ([]diskPiece, error) {
	if volBytes%SectorSize != 0 {
		return nil, fmt.Errorf("FAT32 volume size %d is not sector-aligned", volBytes)
	}
	totalSectors := uint32(volBytes / SectorSize)
	spc := sectorsPerClusterForVolume(totalSectors)
	clusterBytes := uint64(spc) * SectorSize
	tmp1 := totalSectors - fatReservedSecs
	tmp2 := (256*spc + fatNumCopies) / 2
	fatSectors := (tmp1 + tmp2 - 1) / tmp2
	dataStart := fatReservedSecs + fatNumCopies*fatSectors
	if totalSectors <= dataStart {
		return nil, fmt.Errorf("FAT32 volume too small")
	}
	clusters := (totalSectors - dataStart) / spc
	if clusters < 65525 || clusters > MaxFAT32DataCluster {
		return nil, fmt.Errorf("FAT32 cluster count %d out of specification range", clusters)
	}

	state := &fatLayoutState{
		clusterBytes: clusterBytes,
		clusters:     clusters,
		fat:          make([]uint32, clusters+2),
		nextCluster:  2,
		label:        label,
		dosDate:      dt[0],
		dosTime:      dt[1],
	}
	state.fat[0] = 0x0ffffff8
	state.fat[1] = fatEOCValue

	if _, err := state.layOutDir(root, 0, true); err != nil {
		return nil, err
	}
	usedClusters := state.nextCluster - 2

	bs := buildFAT32BootSector(totalSectors, spc, fatSectors, hiddenSectors, label, serial)
	fsInfo := buildFAT32FSInfo(clusters-usedClusters, state.nextCluster)
	fatBytes := make([]byte, uint64(fatSectors)*SectorSize)
	for i, v := range state.fat {
		binary.LittleEndian.PutUint32(fatBytes[i*4:i*4+4], v)
	}

	out := []diskPiece{
		{offset: 0, data: bs},
		{offset: SectorSize, data: fsInfo},
		{offset: 6 * SectorSize, data: append([]byte(nil), bs...)},
		{offset: 7 * SectorSize, data: append([]byte(nil), fsInfo...)},
	}
	for copyIdx := uint32(0); copyIdx < fatNumCopies; copyIdx++ {
		off := uint64(fatReservedSecs+copyIdx*fatSectors) * SectorSize
		out = append(out, diskPiece{offset: off, data: append([]byte(nil), fatBytes...)})
	}
	for _, w := range state.writes {
		paddedLen := ((uint64(len(w.data)) + clusterBytes - 1) / clusterBytes) * clusterBytes
		buf := make([]byte, paddedLen)
		copy(buf, w.data)
		off := uint64(dataStart+(w.cluster-2)*spc) * SectorSize
		out = append(out, diskPiece{offset: off, data: buf})
	}
	return out, nil
}

func (s *fatLayoutState) layOutDir(dir *fatDirNode, parentCluster uint32, isRoot bool) (uint32, error) {
	sorted := append([]fatTreeEntry(nil), dir.entries...)
	sort.Slice(sorted, func(i, j int) bool {
		return strings.ToLower(sorted[i].name) < strings.ToLower(sorted[j].name)
	})

	type plannedName struct {
		short [11]byte
		lfn   []uint16
	}
	taken := make([][11]byte, 0, len(sorted))
	names := make([]plannedName, 0, len(sorted))
	dirEntrySlots := 2 // "." and ".."
	if isRoot {
		dirEntrySlots = 1 // volume label entry
	}
	for _, ent := range sorted {
		short, lfn, err := makeShortAndLFN(ent.name, taken)
		if err != nil {
			return 0, err
		}
		taken = append(taken, short)
		names = append(names, plannedName{short: short, lfn: lfn})
		dirEntrySlots++
		if len(lfn) > 0 {
			dirEntrySlots += (len(lfn) + 12) / 13
		}
	}

	myCluster, err := s.alloc(uint64(dirEntrySlots) * 32)
	if err != nil {
		return 0, err
	}

	var dirBuf bytes.Buffer
	dirBuf.Grow(dirEntrySlots * 32)
	if isRoot {
		e := encodeFATDirEntry(formatVolumeLabel(s.label), fatAttrVolumeID, 0, 0, s.dosDate, s.dosTime)
		dirBuf.Write(e[:])
	} else {
		dot := encodeFATDirEntry([11]byte{'.', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' '}, fatAttrDirectory, myCluster, 0, s.dosDate, s.dosTime)
		dotdot := encodeFATDirEntry([11]byte{'.', '.', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' ', ' '}, fatAttrDirectory, parentCluster, 0, s.dosDate, s.dosTime)
		dirBuf.Write(dot[:])
		dirBuf.Write(dotdot[:])
	}

	for i, ent := range sorted {
		var (
			attr  byte
			first uint32
			size  uint32
		)
		if ent.isDir {
			parentForChild := myCluster
			if isRoot {
				parentForChild = 0 // FAT32 spec encodes root parent as 0 in ".."
			}
			childCluster, err := s.layOutDir(ent.dir, parentForChild, false)
			if err != nil {
				return 0, err
			}
			attr = fatAttrDirectory
			first = childCluster
		} else {
			attr = fatAttrArchive
			size = uint32(len(ent.data))
			if len(ent.data) > 0 {
				fileCluster, err := s.alloc(uint64(len(ent.data)))
				if err != nil {
					return 0, err
				}
				first = fileCluster
				s.writes = append(s.writes, clusterWrite{cluster: fileCluster, data: ent.data})
			}
		}
		if len(names[i].lfn) > 0 {
			for _, lfnEnt := range encodeLFNEntries(names[i].lfn, names[i].short) {
				dirBuf.Write(lfnEnt[:])
			}
		}
		shortEnt := encodeFATDirEntry(names[i].short, attr, first, size, s.dosDate, s.dosTime)
		dirBuf.Write(shortEnt[:])
	}
	s.writes = append(s.writes, clusterWrite{cluster: myCluster, data: dirBuf.Bytes()})
	return myCluster, nil
}

func encodeFATDirEntry(short [11]byte, attr byte, cluster, size uint32, dosDate, dosTime uint16) [32]byte {
	var e [32]byte
	copy(e[0:11], short[:])
	e[11] = attr
	binary.LittleEndian.PutUint16(e[14:16], dosTime)
	binary.LittleEndian.PutUint16(e[16:18], dosDate)
	binary.LittleEndian.PutUint16(e[18:20], dosDate)
	binary.LittleEndian.PutUint16(e[20:22], uint16(cluster>>16))
	binary.LittleEndian.PutUint16(e[22:24], dosTime)
	binary.LittleEndian.PutUint16(e[24:26], dosDate)
	binary.LittleEndian.PutUint16(e[26:28], uint16(cluster&0xffff))
	binary.LittleEndian.PutUint32(e[28:32], size)
	return e
}

func isShortNameChar(r rune) bool {
	if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
		return true
	}
	return strings.ContainsRune("$%'-_@~`!(){}^#&", r)
}

func shortNameTaken(cand [11]byte, taken [][11]byte) bool {
	for _, t := range taken {
		if t == cand {
			return true
		}
	}
	return false
}

func makeShortAndLFN(name string, taken [][11]byte) ([11]byte, []uint16, error) {
	if err := validateFATName(name); err != nil {
		return [11]byte{}, nil, err
	}
	base, ext := name, ""
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		base = name[:dot]
		ext = name[dot+1:]
	}
	allValid := func(s string) bool {
		for _, r := range s {
			if !isShortNameChar(r) {
				return false
			}
		}
		return true
	}
	hasLower := func(s string) bool {
		for _, r := range s {
			if r >= 'a' && r <= 'z' {
				return true
			}
		}
		return false
	}

	if len(base) > 0 && len(base) <= 8 && len(ext) <= 3 && allValid(base) && allValid(ext) {
		var short [11]byte
		for i := range short {
			short[i] = ' '
		}
		copy(short[0:len(base)], strings.ToUpper(base))
		copy(short[8:8+len(ext)], strings.ToUpper(ext))
		if !shortNameTaken(short, taken) {
			if !hasLower(name) {
				return short, nil, nil
			}
			return short, utf16.Encode([]rune(name)), nil
		}
	}

	cleanPart := func(s string, maxLen int) []byte {
		out := make([]byte, 0, maxLen)
		for _, r := range s {
			if r == ' ' || r == '.' {
				continue
			}
			if isShortNameChar(r) {
				if r >= 'a' && r <= 'z' {
					r -= 'a' - 'A'
				}
				out = append(out, byte(r))
			} else {
				out = append(out, '_')
			}
			if len(out) == maxLen {
				break
			}
		}
		return out
	}

	cleanBase := cleanPart(strings.TrimLeft(base, "."), 6)
	if len(cleanBase) == 0 {
		cleanBase = []byte("_")
	}
	cleanExt := cleanPart(ext, 3)

	for n := 1; n < 1000000; n++ {
		tail := fmt.Sprintf("~%d", n)
		keep := len(cleanBase)
		if keep > 8-len(tail) {
			keep = 8 - len(tail)
		}
		var short [11]byte
		for i := range short {
			short[i] = ' '
		}
		copy(short[0:keep], cleanBase[:keep])
		copy(short[keep:keep+len(tail)], tail)
		copy(short[8:8+len(cleanExt)], cleanExt)
		if !shortNameTaken(short, taken) {
			return short, utf16.Encode([]rune(name)), nil
		}
	}
	return [11]byte{}, nil, fmt.Errorf("exhausted 8.3 short names for %q", name)
}

func lfnChecksum(short [11]byte) byte {
	var sum byte
	for _, c := range short {
		sum = ((sum & 1) << 7) + (sum >> 1) + c
	}
	return sum
}

func encodeLFNEntries(nameUTF16 []uint16, short [11]byte) [][32]byte {
	sum := lfnChecksum(short)
	parts := (len(nameUTF16) + 12) / 13
	out := make([][32]byte, 0, parts)
	for i := parts - 1; i >= 0; i-- {
		var e [32]byte
		seq := byte(i + 1)
		if i == parts-1 {
			seq |= 0x40
		}
		e[0] = seq
		e[11] = fatAttrLongName
		e[13] = sum
		for j, off := range lfnCharOffsets {
			k := i*13 + j
			var v uint16 = 0xffff
			if k < len(nameUTF16) {
				v = nameUTF16[k]
			} else if k == len(nameUTF16) {
				v = 0x0000
			}
			binary.LittleEndian.PutUint16(e[off:off+2], v)
		}
		out = append(out, e)
	}
	return out
}

func formatVolumeLabel(label string) [11]byte {
	var out [11]byte
	for i := range out {
		out[i] = ' '
	}
	upper := strings.ToUpper(strings.TrimSpace(label))
	for i := 0; i < len(upper) && i < 11; i++ {
		out[i] = upper[i]
	}
	return out
}

func buildFAT32BootSector(totalSectors, spc, fatSectors, hiddenSectors uint32, label string, serial uint32) []byte {
	b := make([]byte, SectorSize)
	b[0], b[1], b[2] = 0xeb, 0x58, 0x90
	copy(b[3:11], "MSWIN4.1")
	binary.LittleEndian.PutUint16(b[11:13], SectorSize)
	b[13] = byte(spc)
	binary.LittleEndian.PutUint16(b[14:16], uint16(fatReservedSecs))
	b[16] = byte(fatNumCopies)
	b[21] = 0xf8
	binary.LittleEndian.PutUint16(b[24:26], 63)
	binary.LittleEndian.PutUint16(b[26:28], 255)
	binary.LittleEndian.PutUint32(b[28:32], hiddenSectors)
	binary.LittleEndian.PutUint32(b[32:36], totalSectors)
	binary.LittleEndian.PutUint32(b[36:40], fatSectors)
	binary.LittleEndian.PutUint32(b[44:48], 2) // root cluster
	binary.LittleEndian.PutUint16(b[48:50], 1) // FSInfo sector
	binary.LittleEndian.PutUint16(b[50:52], 6) // backup boot sector
	b[64] = 0x80
	b[66] = 0x29
	binary.LittleEndian.PutUint32(b[67:71], serial)
	vol := formatVolumeLabel(label)
	copy(b[71:82], vol[:])
	copy(b[82:90], "FAT32   ")
	b[510], b[511] = 0x55, 0xaa
	return b
}

func buildFAT32FSInfo(freeClusters, nextFree uint32) []byte {
	b := make([]byte, SectorSize)
	binary.LittleEndian.PutUint32(b[0:4], 0x41615252)
	binary.LittleEndian.PutUint32(b[484:488], 0x61417272)
	binary.LittleEndian.PutUint32(b[488:492], freeClusters)
	binary.LittleEndian.PutUint32(b[492:496], nextFree)
	binary.LittleEndian.PutUint32(b[508:512], 0xaa550000)
	return b
}

func dosDateTime(t time.Time) [2]uint16 {
	u := t.UTC()
	y := u.Year()
	if y < 1980 {
		return [2]uint16{0x0021, 0}
	}
	if y > 2107 {
		y = 2107
	}
	date := uint16(((y - 1980) << 9) | (int(u.Month()) << 5) | u.Day())
	tm := uint16((u.Hour() << 11) | (u.Minute() << 5) | (u.Second() / 2))
	return [2]uint16{date, tm}
}
