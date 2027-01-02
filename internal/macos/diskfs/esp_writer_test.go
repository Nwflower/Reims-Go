package diskfs

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildESPImageGPTAndFAT32RoundTrip(t *testing.T) {
	largeBin := make([]byte, 131777) // >100 KiB, non-sector-aligned multi-cluster file
	for i := range largeBin {
		largeBin[i] = byte((i*31 + 17) & 0xff)
	}
	secondLarge := make([]byte, 112000)
	for i := range secondLarge {
		secondLarge[i] = byte((i*13 + 7) & 0xff)
	}

	files := map[string][]byte{
		"EFI/BOOT/BOOTx64.efi":                                         largeBin,
		"EFI/BOOT/.contentFlavour":                                     []byte("OpenCore"),
		"EFI/BOOT/.contentVisibility":                                  []byte("Auxiliary"),
		"EFI/OC/OpenCore.efi":                                          secondLarge,
		"EFI/OC/config.plist":                                          []byte("<?xml version=\"1.0\"?><plist><dict/></plist>\n"),
		"EFI/OC/ACPI/SSDT-EC-USBX.aml":                                 []byte("SSDT-payload"),
		"EFI/OC/Drivers/OpenRuntime.efi":                               []byte("open-runtime"),
		"EFI/OC/Drivers/OpenHfsPlus.efi":                               []byte("open-hfs-plus"),
		"EFI/OC/Drivers/OpenCanopy.efi":                                []byte("open-canopy"),
		"EFI/OC/Kexts/Lilu.kext/Contents/Info.plist":                   []byte("<plist>lilu</plist>"),
		"EFI/OC/Kexts/Lilu.kext/Contents/MacOS/Lilu":                   bytes.Repeat([]byte{0xce, 0xfa, 0xed, 0xfe}, 1024),
		"EFI/OC/Kexts/VirtualSMC.kext/Contents/Info.plist":             []byte("<plist>vsmc</plist>"),
		"EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC":       bytes.Repeat([]byte{0xcf, 0xfa, 0xed, 0xfe}, 2048),
		"EFI/OC/Kexts/VeryLongKextNameAlpha.kext/Contents/Info.plist":  []byte("alpha"),
		"EFI/OC/Kexts/VeryLongKextNameBeta.kext/Contents/Info.plist":   []byte("beta"),
		"EFI/OC/Resources/Image/Acidanthera/GoldenGate/HardDrive.icns": []byte("icns-data"),
		"EFI/OC/EmptyFile.bin":                                         {},
		"EFI/OC/Tools/":                                                nil,
	}
	// Add >20 files in one directory so directory entries span multiple 512B clusters.
	for i := 0; i < 24; i++ {
		name := "EFI/OC/Resources/Font/LongFontResourceEntry_" + string(rune('A'+i)) + "_2x.png"
		files[name] = []byte("font-entry-" + string(rune('A'+i)))
	}
	// Exact multiples of 13 UTF-16 code units (13 and 26) must follow the
	// Microsoft FAT32 specification: no NUL terminator and no extra LFN entry.
	files["EFI/OC/Kexts/Exact13Ch.txt"] = []byte("exact-13-payload")
	files["EFI/OC/Kexts/Exact26CharactersName!.txt"] = []byte("exact-26-payload")

	dst := filepath.Join(t.TempDir(), "opencore-esp.img")
	if err := BuildESPImage(dst, 64, files); err != nil {
		t.Fatalf("BuildESPImage: %v", err)
	}

	f, err := os.Open(dst)
	if err != nil {
		t.Fatalf("open built image: %v", err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		t.Fatalf("stat built image: %v", err)
	}
	wantDiskSize := int64(64 << 20)
	if st.Size() != wantDiskSize {
		t.Fatalf("disk size = %d, want %d", st.Size(), wantDiskSize)
	}

	reader := NewFileReader(f)
	verifyGPTIntegrity(t, reader, uint64(wantDiskSize))

	// Verify existing diskfs GPT + FAT32 readers parse and match every file byte-for-byte.
	esp, err := FindGPTPartitionByType(reader, ESPTypeGUID)
	if err != nil {
		t.Fatalf("FindGPTPartitionByType: %v", err)
	}
	partReader, err := PartitionReader(reader, esp)
	if err != nil {
		t.Fatalf("PartitionReader: %v", err)
	}
	fs, err := OpenFAT32(partReader, 0)
	if err != nil {
		t.Fatalf("OpenFAT32: %v", err)
	}

	// Verify backup boot sector (sector 6), FSInfo (sectors 1 & 7), and dual FATs match.
	var bs0, bs6, fsi1, fsi7 [SectorSize]byte
	if err := partReader.ReadAt(0, bs0[:]); err != nil {
		t.Fatal(err)
	}
	if err := partReader.ReadAt(6*SectorSize, bs6[:]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bs0[:], bs6[:]) {
		t.Fatal("backup boot sector does not match primary boot sector")
	}
	if err := partReader.ReadAt(SectorSize, fsi1[:]); err != nil {
		t.Fatal(err)
	}
	if err := partReader.ReadAt(7*SectorSize, fsi7[:]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fsi1[:], fsi7[:]) {
		t.Fatal("backup FSInfo sector does not match primary FSInfo sector")
	}
	if binary.LittleEndian.Uint32(fsi1[0:4]) != 0x41615252 || binary.LittleEndian.Uint32(fsi1[484:488]) != 0x61417272 {
		t.Fatalf("invalid FSInfo signatures")
	}
	fat1 := make([]byte, fs.FatBytes)
	fat2 := make([]byte, fs.FatBytes)
	if err := partReader.ReadAt(fs.FatOffset, fat1); err != nil {
		t.Fatal(err)
	}
	if err := partReader.ReadAt(fs.FatOffset+fs.FatBytes, fat2); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(fat1, fat2) {
		t.Fatal("FAT copy 1 and FAT copy 2 differ")
	}

	// Verify every file byte-for-byte via FindPath + ReadFile and verify LFN checksums.
	for rel, want := range files {
		if strings.HasSuffix(rel, "/") {
			ent, err := fs.FindPath(strings.TrimSuffix(rel, "/"))
			if err != nil || ent == nil || ent.Attr&fatAttrDirectory == 0 {
				t.Fatalf("empty dir %q missing or not a directory: ent=%+v err=%v", rel, ent, err)
			}
			continue
		}
		got, err := fs.ReadFile(rel)
		if err != nil {
			t.Fatalf("ReadFile(%q): %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("ReadFile(%q) mismatch: got %d bytes, want %d bytes", rel, len(got), len(want))
		}
		if len(want) > 0 {
			ent, err := fs.FindPath(rel)
			if err != nil || ent == nil {
				t.Fatalf("FindPath(%q): %v", rel, err)
			}
			if !fs.IsContiguous(ent.FirstCluster, int64(ent.Size)) {
				t.Fatalf("expected %q to occupy a clean contiguous cluster chain", rel)
			}
		}
	}

	// Verify LFN checksums on EFI/OC/Kexts directory raw entries.
	kextsDir, err := fs.FindPath("EFI/OC/Kexts")
	if err != nil || kextsDir == nil {
		t.Fatalf("FindPath(EFI/OC/Kexts): %v", err)
	}
	verifyDirLFNChecksums(t, fs, kextsDir.FirstCluster)

	// Walk must see all expected files and directories.
	walked := make(map[string]bool)
	if err := fs.Walk(func(p string, ent DirEntry) error {
		walked[strings.ToLower(p)] = true
		return nil
	}); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	for rel := range files {
		clean := strings.ToLower(strings.TrimSuffix(rel, "/"))
		if !walked[clean] {
			t.Fatalf("Walk missed %q", rel)
		}
	}
}

func verifyGPTIntegrity(t *testing.T, r BlockReader, diskSize uint64) {
	t.Helper()
	totalSectors := diskSize / SectorSize

	var mbr [SectorSize]byte
	if err := r.ReadAt(0, mbr[:]); err != nil {
		t.Fatalf("read MBR: %v", err)
	}
	if mbr[510] != 0x55 || mbr[511] != 0xaa || mbr[446+4] != 0xee {
		t.Fatalf("invalid protective MBR: sig=%x%x type=%x", mbr[510], mbr[511], mbr[446+4])
	}

	for _, tc := range []struct {
		name       string
		hdrLBA     uint64
		altLBA     uint64
		entriesLBA uint64
	}{
		{"primary", 1, totalSectors - 1, 2},
		{"backup", totalSectors - 1, 1, totalSectors - 1 - gptEntrySectors},
	} {
		var hdr [SectorSize]byte
		if err := r.ReadAt(tc.hdrLBA*SectorSize, hdr[:]); err != nil {
			t.Fatalf("read %s GPT header: %v", tc.name, err)
		}
		if string(hdr[0:8]) != "EFI PART" {
			t.Fatalf("%s GPT signature = %q", tc.name, string(hdr[0:8]))
		}
		if got := binary.LittleEndian.Uint64(hdr[24:32]); got != tc.hdrLBA {
			t.Fatalf("%s MyLBA = %d, want %d", tc.name, got, tc.hdrLBA)
		}
		if got := binary.LittleEndian.Uint64(hdr[32:40]); got != tc.altLBA {
			t.Fatalf("%s AlternateLBA = %d, want %d", tc.name, got, tc.altLBA)
		}
		if got := binary.LittleEndian.Uint64(hdr[72:80]); got != tc.entriesLBA {
			t.Fatalf("%s EntriesLBA = %d, want %d", tc.name, got, tc.entriesLBA)
		}
		wantHdrCRC := binary.LittleEndian.Uint32(hdr[16:20])
		var zeroed [92]byte
		copy(zeroed[:], hdr[:92])
		zeroed[16], zeroed[17], zeroed[18], zeroed[19] = 0, 0, 0, 0
		if gotCRC := crc32.ChecksumIEEE(zeroed[:]); gotCRC != wantHdrCRC {
			t.Fatalf("%s GPT header CRC = %#x, want %#x", tc.name, gotCRC, wantHdrCRC)
		}
		entries := make([]byte, gptNumEntries*gptEntrySize)
		if err := r.ReadAt(tc.entriesLBA*SectorSize, entries); err != nil {
			t.Fatalf("read %s GPT entries: %v", tc.name, err)
		}
		wantEntriesCRC := binary.LittleEndian.Uint32(hdr[88:92])
		if gotCRC := crc32.ChecksumIEEE(entries); gotCRC != wantEntriesCRC {
			t.Fatalf("%s GPT entries CRC = %#x, want %#x", tc.name, gotCRC, wantEntriesCRC)
		}
		if !bytes.Equal(entries[:16], ESPTypeGUID[:]) {
			t.Fatalf("%s partition 0 is not ESPTypeGUID", tc.name)
		}
	}
}

func verifyDirLFNChecksums(t *testing.T, fs *FAT32, dirCluster uint32) {
	t.Helper()
	raw, err := fs.ReadChain(dirCluster, 0)
	if err != nil {
		t.Fatalf("ReadChain(dir): %v", err)
	}
	var pendingChecksums []byte
	lfnCount := 0
	for pos := 0; pos+32 <= len(raw); pos += 32 {
		e := raw[pos : pos+32]
		if e[0] == 0x00 {
			break
		}
		if e[11] == fatAttrLongName {
			pendingChecksums = append(pendingChecksums, e[13])
			lfnCount++
			continue
		}
		if len(pendingChecksums) > 0 {
			var short [11]byte
			copy(short[:], e[0:11])
			want := lfnChecksum(short)
			for _, got := range pendingChecksums {
				if got != want {
					t.Fatalf("LFN checksum mismatch for short name %q: got %#x, want %#x", string(short[:]), got, want)
				}
			}
			pendingChecksums = nil
		}
	}
	if lfnCount == 0 {
		t.Fatal("expected LFN entries in EFI/OC/Kexts directory")
	}
}

func TestESPBuilderValidationAndCustomOptions(t *testing.T) {
	b := NewESPBuilder(40)
	b.VolumeLabel = "MYEFI"
	b.ModTime = time.Date(2026, 10, 12, 1, 2, 4, 0, time.UTC)

	if err := b.AddFile("EFI/test.txt", []byte("one")); err != nil {
		t.Fatalf("AddFile: %v", err)
	}
	// Case-insensitive duplicate must fail.
	if err := b.AddFile("efi/TEST.TXT", []byte("two")); err == nil {
		t.Fatal("expected duplicate case-insensitive file error")
	}
	// File/dir collision must fail.
	if err := b.AddFile("EFI/test.txt/child", []byte("three")); err == nil {
		t.Fatal("expected file/dir collision error")
	}
	// Invalid character must fail.
	if err := b.AddFile("EFI/bad:name.txt", []byte("four")); err == nil {
		t.Fatal("expected illegal FAT32 character error")
	}

	raw, err := b.BuildBytes()
	if err != nil {
		t.Fatalf("BuildBytes: %v", err)
	}
	disk := memDisk(raw)
	esp, err := FindGPTPartitionByType(disk, ESPTypeGUID)
	if err != nil {
		t.Fatalf("FindGPTPartitionByType: %v", err)
	}
	fs, err := OpenFAT32(disk, esp.ByteOffset())
	if err != nil {
		t.Fatalf("OpenFAT32: %v", err)
	}
	got, err := fs.ReadFile("EFI/test.txt")
	if err != nil || string(got) != "one" {
		t.Fatalf("ReadFile = (%q, %v), want (one, nil)", string(got), err)
	}

	// Undersized image must be rejected.
	tooSmall := NewESPBuilder(16)
	if _, err := tooSmall.BuildBytes(); err == nil {
		t.Fatal("expected error for <40 MiB FAT32 ESP")
	}
}

func TestFAT32LFNExactMultipleOf13SpecAndRoundTrip(t *testing.T) {
	// Per Microsoft FAT32 specification (fatgen103.doc), names whose UTF-16
	// length is an exact multiple of 13 fill all 13 character slots of the final
	// LFN entry with no 0x0000 NUL terminator, no 0xFFFF padding, and no extra entry.
	for _, tc := range []struct {
		name      string
		wantParts int
	}{
		{"Exact13Ch.txt", 1},
		{"Exact26CharactersName!.txt", 2},
	} {
		if len(tc.name) != tc.wantParts*13 {
			t.Fatalf("test fixture %q len = %d, want %d", tc.name, len(tc.name), tc.wantParts*13)
		}
		var short [11]byte
		copy(short[:], "EXACT~1 TXT")
		utf16Name := make([]uint16, len(tc.name))
		for i, r := range tc.name {
			utf16Name[i] = uint16(r)
		}
		entries := encodeLFNEntries(utf16Name, short)
		if len(entries) != tc.wantParts {
			t.Fatalf("%q: encodeLFNEntries len = %d, want %d", tc.name, len(entries), tc.wantParts)
		}
		for _, e := range entries {
			for _, off := range lfnCharOffsets {
				v := binary.LittleEndian.Uint16(e[off : off+2])
				if v == 0x0000 || v == 0xffff {
					t.Fatalf("%q: unexpected terminator/padding 0x%04x in exact 13-multiple LFN entry", tc.name, v)
				}
			}
		}

		b := NewESPBuilder(40)
		wantData := []byte("payload-" + tc.name)
		if err := b.AddFile("EFI/OC/"+tc.name, wantData); err != nil {
			t.Fatalf("AddFile(%q): %v", tc.name, err)
		}
		raw, err := b.BuildBytes()
		if err != nil {
			t.Fatalf("BuildBytes(%q): %v", tc.name, err)
		}
		disk := memDisk(raw)
		esp, err := FindGPTPartitionByType(disk, ESPTypeGUID)
		if err != nil {
			t.Fatal(err)
		}
		fs, err := OpenFAT32(disk, esp.ByteOffset())
		if err != nil {
			t.Fatal(err)
		}
		ent, err := fs.FindPath("EFI/OC/" + tc.name)
		if err != nil || ent == nil || ent.Name != tc.name {
			t.Fatalf("FindPath(%q) = (%+v, %v)", tc.name, ent, err)
		}
		got, err := fs.ReadFile("EFI/OC/" + tc.name)
		if err != nil || !bytes.Equal(got, wantData) {
			t.Fatalf("ReadFile(%q) = (%q, %v), want %q", tc.name, got, err, wantData)
		}
	}
}
