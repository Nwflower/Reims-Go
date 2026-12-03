package opencore

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"
)

// RewriteImageFiles 在独立 raw 副本中编辑 EFI，全部成功后才替换原镜像。
// 临时镜像与原镜像同目录，避免系统临时目录和跨卷替换。
func RewriteImageFiles(ctx context.Context, imagePath, qemuImg string, env []string, files map[string][]byte) error {
	stage, err := os.MkdirTemp(filepath.Dir(imagePath), ".opencore-edit-")
	if err != nil {
		return err
	}
	defer func() {
		if stage != "" {
			_ = os.RemoveAll(stage)
		}
	}()
	raw := filepath.Join(stage, "efi.raw")
	if err := runQemuImg(ctx, qemuImg, env, "convert", "-O", "raw", imagePath, raw); err != nil {
		return err
	}
	if err := writeImageFiles(raw, files); err != nil {
		return err
	}
	candidate := raw
	if strings.HasSuffix(strings.ToLower(imagePath), ".qcow2") {
		candidate = filepath.Join(stage, "efi.qcow2")
		if err := runQemuImg(ctx, qemuImg, env, "convert", "-f", "raw", "-O", "qcow2", raw, candidate); err != nil {
			return err
		}
	}
	// 保留上一份可启动镜像；失败时原样回退。
	backup := filepath.Join(stage, "original")
	if err := os.Rename(imagePath, backup); err != nil {
		return err
	}
	if err := os.Rename(candidate, imagePath); err != nil {
		if restoreErr := os.Rename(backup, imagePath); restoreErr != nil {
			// 恢复失败时保留副本，不让延迟清理删除唯一原件。
			stage = ""
			return fmt.Errorf("replace EFI: %v; restore %s: %w", err, backup, restoreErr)
		}
		return err
	}
	return nil
}

func writeImageFiles(imagePath string, files map[string][]byte) error {
	d, _, err := openDisk(imagePath, true)
	if err != nil {
		return err
	}
	defer d.Close()
	esp, err := findESPStart(d)
	if err != nil {
		return err
	}
	fs, err := openFAT32(d, esp)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.HasPrefix(name, "../") {
			return fmt.Errorf("invalid EFI path %q", name)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		parts := strings.Split(name, "/")
		dir := fs.rootCluster
		for i, part := range parts {
			isDir := i < len(parts)-1
			e, err := fs.ensureEntry(dir, part, isDir)
			if err != nil {
				return fmt.Errorf("write EFI %s: %w", name, err)
			}
			if isDir {
				dir = e.firstCluster
			} else if err := fs.writeFile(e, files[name], true); err != nil {
				return fmt.Errorf("write EFI %s: %w", name, err)
			}
		}
	}
	return nil
}

func (f *fat32FS) allocateCluster() (uint32, error) {
	c, err := f.findFreeCluster(1)
	if err != nil {
		return 0, err
	}
	if err := f.writeFAT(c, 0x0fffffff); err != nil {
		return 0, err
	}
	return c, f.disk.WriteAt(f.clusterOffset(c), make([]byte, f.clusterSize))
}

func (f *fat32FS) directorySlots(dir uint32, count int) (uint64, error) {
	if count*32 > int(f.clusterSize) {
		return 0, fmt.Errorf("EFI filename exceeds directory slot capacity")
	}
	chain, err := f.clusterChain(dir)
	if err != nil || len(chain) == 0 {
		return 0, fmt.Errorf("invalid EFI directory: %w", err)
	}
	buf := make([]byte, f.clusterSize)
	for _, c := range chain {
		if err := f.disk.ReadAt(f.clusterOffset(c), buf); err != nil {
			return 0, err
		}
		free := 0
		for pos := 0; pos+32 <= len(buf); pos += 32 {
			if buf[pos] == 0 || buf[pos] == 0xe5 {
				free++
			} else {
				free = 0
			}
			if free == count {
				return f.clusterOffset(c) + uint64(pos-(count-1)*32), nil
			}
		}
	}
	c, err := f.allocateCluster()
	if err != nil {
		return 0, err
	}
	if err := f.writeFAT(chain[len(chain)-1], c); err != nil {
		return 0, err
	}
	return f.clusterOffset(c), nil
}

func (f *fat32FS) ensureEntry(dir uint32, name string, isDir bool) (*fatEntry, error) {
	e, err := f.findInDir(dir, name)
	if err != nil {
		return nil, err
	}
	if e != nil {
		var raw [32]byte
		if err := f.disk.ReadAt(e.dirEntryOff, raw[:]); err != nil {
			return nil, err
		}
		if (raw[11]&0x10 != 0) != isDir {
			return nil, fmt.Errorf("EFI entry type conflict: %s", name)
		}
		return e, nil
	}
	chars := utf16.Encode([]rune(name))
	if len(chars) == 0 || len(chars) > 255 || strings.ContainsAny(name, ":*?\"<>|") || name == "." || name == ".." {
		return nil, fmt.Errorf("invalid EFI filename %q", name)
	}
	var short string
	for i := 1; i < 1000000; i++ {
		short = fmt.Sprintf("RG%06d.DAT", i)
		other, err := f.findInDir(dir, short)
		if err != nil {
			return nil, err
		}
		if other == nil {
			break
		}
	}
	sfn := []byte(strings.ReplaceAll(short, ".", ""))
	var checksum byte
	for _, b := range sfn {
		checksum = (checksum>>1 | checksum<<7) + b
	}
	lfnCount := (len(chars) + 12) / 13
	off, err := f.directorySlots(dir, lfnCount+1)
	if err != nil {
		return nil, err
	}
	cluster, err := f.allocateCluster()
	if err != nil {
		return nil, err
	}
	entries := make([]byte, (lfnCount+1)*32)
	positions := []int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30}
	for n := lfnCount; n >= 1; n-- {
		entry := entries[(lfnCount-n)*32:][:32]
		entry[0], entry[11], entry[13] = byte(n), 0x0f, checksum
		if n == lfnCount {
			entry[0] |= 0x40
		}
		for j, pos := range positions {
			idx := (n-1)*13 + j
			ch := uint16(0xffff)
			if idx < len(chars) {
				ch = chars[idx]
			} else if idx == len(chars) {
				ch = 0
			}
			binary.LittleEndian.PutUint16(entry[pos:], ch)
		}
	}
	raw := entries[lfnCount*32:]
	copy(raw, sfn)
	raw[11] = 0x20
	if isDir {
		raw[11] = 0x10
		// FAT 目录的 . 和 .. 项使用标准短文件名。
		dots := make([]byte, 64)
		for i, target := range []uint32{cluster, dir} {
			entry := dots[i*32:][:32]
			copy(entry, "           ")
			entry[0], entry[11] = '.', 0x10
			if i == 1 {
				entry[1] = '.'
			}
			binary.LittleEndian.PutUint16(entry[20:], uint16(target>>16))
			binary.LittleEndian.PutUint16(entry[26:], uint16(target))
		}
		if err := f.disk.WriteAt(f.clusterOffset(cluster), dots); err != nil {
			return nil, err
		}
	}
	binary.LittleEndian.PutUint16(raw[20:], uint16(cluster>>16))
	binary.LittleEndian.PutUint16(raw[26:], uint16(cluster))
	if err := f.disk.WriteAt(off, entries); err != nil {
		return nil, err
	}
	return &fatEntry{name: name, firstCluster: cluster, dirEntryOff: off + uint64(lfnCount*32)}, nil
}
