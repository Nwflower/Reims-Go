package ocr

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"io"
	"strings"
)

// dllImportsLibrary inspects a Windows PE binary's import directory without
// loading or executing it and reports whether it dynamically links targetLib
// (for example "onnxruntime.dll"). Official RapidAI/RapidOcrOnnx static-MT
// releases link onnxruntime statically; custom dynamic builds import
// onnxruntime.dll.
//
// Go's stdlib (*pe.File).ImportedLibraries is currently an unimplemented stub,
// so we parse IMAGE_DIRECTORY_ENTRY_IMPORT directly from PE32/PE32+ headers.
func dllImportsLibrary(dllPath, targetLib string) bool {
	f, err := pe.Open(dllPath)
	if err != nil {
		return false
	}
	defer f.Close()
	importDir, ok := peImportDirectory(f)
	if !ok || importDir.VirtualAddress == 0 {
		return false
	}
	sec, off := findPESection(f, importDir.VirtualAddress)
	if sec == nil {
		return false
	}
	const descSize = 20
	const maxDescriptors = 4096
	var desc [descSize]byte
	for i := 0; i < maxDescriptors; i++ {
		pos := int64(off) + int64(i)*descSize
		if pos+descSize > int64(sec.Size) {
			break
		}
		n, err := sec.ReadAt(desc[:], pos)
		if n < descSize || (err != nil && err != io.EOF) {
			break
		}
		origFirstThunk := binary.LittleEndian.Uint32(desc[0:4])
		nameRVA := binary.LittleEndian.Uint32(desc[12:16])
		firstThunk := binary.LittleEndian.Uint32(desc[16:20])
		if origFirstThunk == 0 && nameRVA == 0 && firstThunk == 0 {
			break
		}
		if nameRVA == 0 {
			continue
		}
		if name := readPECString(f, nameRVA); strings.EqualFold(strings.TrimSpace(name), targetLib) {
			return true
		}
	}
	return false
}

func peImportDirectory(f *pe.File) (pe.DataDirectory, bool) {
	switch oh := f.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		if len(oh.DataDirectory) <= pe.IMAGE_DIRECTORY_ENTRY_IMPORT {
			return pe.DataDirectory{}, false
		}
		return oh.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_IMPORT], true
	case *pe.OptionalHeader32:
		if len(oh.DataDirectory) <= pe.IMAGE_DIRECTORY_ENTRY_IMPORT {
			return pe.DataDirectory{}, false
		}
		return oh.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_IMPORT], true
	default:
		return pe.DataDirectory{}, false
	}
}

func findPESection(f *pe.File, rva uint32) (*pe.Section, uint32) {
	for _, s := range f.Sections {
		if rva < s.VirtualAddress {
			continue
		}
		off := rva - s.VirtualAddress
		limit := s.Size
		if s.VirtualSize > 0 && s.VirtualSize < limit {
			limit = s.VirtualSize
		}
		if off < limit {
			return s, off
		}
	}
	return nil, 0
}

func readPECString(f *pe.File, rva uint32) string {
	sec, off := findPESection(f, rva)
	if sec == nil {
		return ""
	}
	avail := int(sec.Size - off)
	if avail <= 0 {
		return ""
	}
	if avail > 260 {
		avail = 260
	}
	buf := make([]byte, avail)
	n, err := sec.ReadAt(buf, int64(off))
	if n == 0 || (err != nil && err != io.EOF) {
		return ""
	}
	buf = buf[:n]
	if idx := bytes.IndexByte(buf, 0); idx >= 0 {
		buf = buf[:idx]
	}
	return string(buf)
}
