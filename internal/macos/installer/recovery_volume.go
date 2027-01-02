package installer

import (
	"encoding/binary"
	"os"
	"unicode/utf16"
)

// A fixed FAT32 tree with contiguous extents for BaseSystem.dmg and its
// signed chunklist. Reserve two clusters for directories and spare space
// beyond the data, including the FAT32 minimum of 65,525 data clusters.
type recoveryVolume struct {
	dmgSize   uint32
	chunklist []byte
}

func fatClusters(size uint32) uint32 { return (size-1)/4096 + 1 }
func (v *recoveryVolume) clusters() uint32 {
	return max(65536, 2+fatClusters(v.dmgSize)+fatClusters(uint32(len(v.chunklist)))+256)
}
func (v *recoveryVolume) fatSectors() uint32 { return (v.clusters() + 2 + 127) / 128 }
func (v *recoveryVolume) sectors() uint64    { return uint64(32 + 2*v.fatSectors() + 8*v.clusters()) }

func (v *recoveryVolume) write(f *os.File, start uint64) error {
	le := binary.LittleEndian
	boot := make([]byte, 512)
	copy(boot, []byte{0xeb, 0x58, 0x90})
	copy(boot[3:], "MSWIN4.1")
	le.PutUint16(boot[11:], 512)
	boot[13] = 8
	le.PutUint16(boot[14:], 32)
	boot[16] = 2
	boot[21] = 0xf8
	le.PutUint16(boot[24:], 63)
	le.PutUint16(boot[26:], 255)
	le.PutUint32(boot[28:], uint32(start))
	le.PutUint32(boot[32:], uint32(v.sectors()))
	le.PutUint32(boot[36:], v.fatSectors())
	le.PutUint32(boot[44:], 2)
	le.PutUint16(boot[48:], 1)
	le.PutUint16(boot[50:], 6)
	boot[64], boot[66] = 0x80, 0x29
	le.PutUint32(boot[67:], uint32(start))
	copy(boot[71:], "RECOVERY   FAT32   ")
	boot[510], boot[511] = 0x55, 0xaa
	info := make([]byte, 512)
	le.PutUint32(info, 0x41615252)
	le.PutUint32(info[484:], 0x61417272)
	le.PutUint32(info[488:], 0xffffffff)
	le.PutUint32(info[492:], 0xffffffff)
	info[510], info[511] = 0x55, 0xaa
	fat := make([]byte, 512*v.fatSectors())
	chain := func(first, n uint32) {
		for i := first; i < first+n-1; i++ {
			le.PutUint32(fat[4*i:], i+1)
		}
		le.PutUint32(fat[4*(first+n-1):], 0x0fffffff)
	}
	le.PutUint32(fat, 0x0ffffff8)
	for j := uint32(1); j <= 3; j++ {
		chain(j, 1)
	}
	chunkStart := uint32(4)
	chunkSize := uint32(len(v.chunklist))
	dmgStart := chunkStart + fatClusters(chunkSize)
	chain(chunkStart, fatClusters(chunkSize))
	chain(dmgStart, fatClusters(v.dmgSize))
	root := fatEntry(nil, "", "RECOVERY   ", 8, 0, 0)
	root = fatEntry(root, "com.apple.recovery.boot", "COMAPP~1BOO", 16, 3, 0)
	dir := fatEntry(nil, "", ".          ", 16, 3, 0)
	dir = fatEntry(dir, "", "..         ", 16, 0, 0)
	dir = fatEntry(dir, "BaseSystem.chunklist", "BASESY~1CHU", 32, chunkStart, chunkSize)
	dir = fatEntry(dir, "BaseSystem.dmg", "BASESY~1DMG", 32, dmgStart, v.dmgSize)
	data := 32 + 2*v.fatSectors()
	for _, region := range []struct {
		sector uint32
		buf    []byte
	}{
		{0, boot}, {1, info}, {6, boot}, {7, info}, {32, fat}, {32 + v.fatSectors(), fat},
		{data, root}, {data + 8, dir}, {data + 16, v.chunklist},
	} {
		if _, err := f.WriteAt(region.buf, int64(start+uint64(region.sector))*512); err != nil {
			return err
		}
	}
	return nil
}

// FAT long names are stored in reverse groups of 13 UTF-16 code units.
func fatEntry(dir []byte, name, short string, attr byte, cluster, size uint32) []byte {
	var sum byte
	for i := range len(short) {
		sum = (sum>>1 | sum<<7) + short[i]
	}
	chars := utf16.Encode([]rune(name))
	for n := (len(chars) + 12) / 13; n > 0; n-- {
		var lfn [32]byte
		lfn[0], lfn[11], lfn[13] = byte(n), 15, sum
		if n*13 >= len(chars) {
			lfn[0] |= 64
		}
		for i, pos := range []int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30} {
			index := (n-1)*13 + i
			var ch uint16
			if index < len(chars) {
				ch = chars[index]
			} else if index > len(chars) {
				ch = 0xffff
			}
			binary.LittleEndian.PutUint16(lfn[pos:], ch)
		}
		dir = append(dir, lfn[:]...)
	}
	var e [32]byte
	copy(e[:11], short)
	e[11] = attr
	binary.LittleEndian.PutUint16(e[20:], uint16(cluster>>16))
	binary.LittleEndian.PutUint16(e[26:], uint16(cluster))
	binary.LittleEndian.PutUint32(e[28:], size)
	return append(dir, e[:]...)
}
