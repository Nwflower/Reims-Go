//go:build windows

package ocr

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

// TestRapidOCRCABILayoutMatchesUpstreamHeader verifies exact byte sizes and
// field offsets against RapidAI/RapidOcrOnnx@675e73fe4c8b9e1d0be558bb5959a1b37696ed90
// include/OcrLiteCApi.h on Windows x64 (LLP64 where int=4 and long=4).
func TestRapidOCRCABILayoutMatchesUpstreamHeader(t *testing.T) {
	if got := unsafe.Sizeof(rapidOCRParam{}); got != 28 {
		t.Fatalf("sizeof(OCR_PARAM) = %d, want 28", got)
	}
	if got := unsafe.Sizeof(rapidOCRPoint{}); got != 16 {
		t.Fatalf("sizeof(OCR_POINT) = %d, want 16", got)
	}
	if got := unsafe.Sizeof(rapidOCRInput{}); got != 32 {
		t.Fatalf("sizeof(OCR_INPUT) = %d, want 32", got)
	}
	if off := unsafe.Offsetof(rapidOCRInput{}.Data); off != 0 {
		t.Fatalf("offsetof(OCR_INPUT.data) = %d, want 0", off)
	}
	if off := unsafe.Offsetof(rapidOCRInput{}.Type); off != 8 {
		t.Fatalf("offsetof(OCR_INPUT.type) = %d, want 8", off)
	}
	if off := unsafe.Offsetof(rapidOCRInput{}.DataLength); off != 24 {
		t.Fatalf("offsetof(OCR_INPUT.dataLength) = %d, want 24", off)
	}
	if got := unsafe.Sizeof(rapidOCRTextBlock{}); got != 88 {
		t.Fatalf("sizeof(TEXT_BLOCK) = %d, want 88", got)
	}
	if off := unsafe.Offsetof(rapidOCRTextBlock{}.AngleTime); off != 24 {
		t.Fatalf("offsetof(TEXT_BLOCK.angleTime) = %d, want 24", off)
	}
	if off := unsafe.Offsetof(rapidOCRTextBlock{}.Text); off != 32 {
		t.Fatalf("offsetof(TEXT_BLOCK.text) = %d, want 32", off)
	}
	if off := unsafe.Offsetof(rapidOCRTextBlock{}.TextLength); off != 64 {
		t.Fatalf("offsetof(TEXT_BLOCK.textLength) = %d, want 64", off)
	}
	if got := unsafe.Sizeof(rapidOCRResult{}); got != 32 {
		t.Fatalf("sizeof(OCR_RESULT) = %d, want 32", got)
	}
	if off := unsafe.Offsetof(rapidOCRResult{}.TextBlocks); off != 8 {
		t.Fatalf("offsetof(OCR_RESULT.textBlocks) = %d, want 8", off)
	}
	if off := unsafe.Offsetof(rapidOCRResult{}.TextBlocksLength); off != 16 {
		t.Fatalf("offsetof(OCR_RESULT.textBlocksLength) = %d, want 16", off)
	}
}

func TestExtractRapidOCRResultHandlesUpstreamTextLengthAndBoxes(t *testing.T) {
	// Upstream OcrLiteCApi.cpp allocates text without a trailing NUL byte and sets
	// textLength = len(text) + 1. Verify we read exact len(text) bytes safely.
	txt1 := []byte("Utilities Terminal")
	pts1 := []rapidOCRPoint{
		{X: 100.2, Y: 10.4},
		{X: 280.7, Y: 10.1},
		{X: 280.5, Y: 32.8},
		{X: 100.0, Y: 32.2},
	}
	txt2 := []byte("继续")
	pts2 := []rapidOCRPoint{
		{X: 900, Y: 620},
		{X: 980, Y: 620},
		{X: 980, Y: 650},
		{X: 900, Y: 650},
	}
	blocks := []rapidOCRTextBlock{
		{
			BoxPoint:       &pts1[0],
			BoxPointLength: uint64(len(pts1)),
			Text:           &txt1[0],
			TextLength:     uint64(len(txt1) + 1),
		},
		{
			BoxPoint:       &pts2[0],
			BoxPointLength: uint64(len(pts2)),
			Text:           &txt2[0],
			TextLength:     uint64(len(txt2) + 1),
		},
	}
	res := rapidOCRResult{
		TextBlocks:       &blocks[0],
		TextBlocksLength: uint64(len(blocks)),
	}
	got := extractRapidOCRResult(&res)
	if got.Backend != "rapidocr" || len(got.Lines) != 2 {
		t.Fatalf("unexpected extracted result: %+v", got)
	}
	if got.Lines[0].Text != "Utilities Terminal" || len(got.Lines[0].Words) != 2 {
		t.Fatalf("line 0 = %+v, want 2 split words", got.Lines[0])
	}
	wantRect0 := image.Rect(100, 10, 281, 33)
	if got.Lines[0].Rect != wantRect0 {
		t.Fatalf("line 0 rect = %v, want %v", got.Lines[0].Rect, wantRect0)
	}
	if got.Lines[1].Text != "继续" || got.Lines[1].Rect != image.Rect(900, 620, 980, 650) {
		t.Fatalf("line 1 = %+v", got.Lines[1])
	}
}

// buildMinimalPE64WithImport constructs a minimal valid PE32+ image whose
// import table declares importDLL (e.g. "onnxruntime.dll") so debug/pe parses it.
func buildMinimalPE64WithImport(importDLL string) []byte {
	// Layout:
	// 0x000..0x040: DOS header (e_lfanew = 0x80)
	// 0x080..0x084: "PE\0\0"
	// 0x084..0x098: COFF FileHeader (20 bytes)
	// 0x098..0x188: OptionalHeader64 (240 bytes, 16 data directories)
	// 0x188..0x1B0: 1 SectionHeader ".rdata" (40 bytes), VA=0x1000, RawPtr=0x200, Size=0x200
	// 0x200..0x400: .rdata section containing 2 IMAGE_IMPORT_DESCRIPTORs (40 bytes) + DLL name string
	buf := make([]byte, 0x400)
	buf[0] = 'M'
	buf[1] = 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:0x40], 0x80)

	copy(buf[0x80:0x84], []byte{'P', 'E', 0, 0})
	// COFF FileHeader
	binary.LittleEndian.PutUint16(buf[0x84:0x86], 0x8664) // IMAGE_FILE_MACHINE_AMD64
	binary.LittleEndian.PutUint16(buf[0x86:0x88], 1)      // NumberOfSections
	binary.LittleEndian.PutUint16(buf[0x94:0x96], 0xF0)   // SizeOfOptionalHeader (240)
	binary.LittleEndian.PutUint16(buf[0x96:0x98], 0x2022) // DLL | EXECUTABLE_IMAGE

	// OptionalHeader64
	opt := 0x98
	binary.LittleEndian.PutUint16(buf[opt:opt+2], 0x20b) // PE32+
	binary.LittleEndian.PutUint32(buf[opt+108:opt+112], 16) // NumberOfRvaAndSizes
	// DataDirectory[1] = Import Table: RVA=0x1000, Size=40
	if importDLL != "" {
		binary.LittleEndian.PutUint32(buf[opt+112+8:opt+112+12], 0x1000)
		binary.LittleEndian.PutUint32(buf[opt+112+12:opt+112+16], 40)
	}

	// SectionHeader ".rdata"
	sec := 0x188
	copy(buf[sec:sec+6], ".rdata")
	binary.LittleEndian.PutUint32(buf[sec+8:sec+12], 0x200)   // VirtualSize
	binary.LittleEndian.PutUint32(buf[sec+12:sec+16], 0x1000) // VirtualAddress
	binary.LittleEndian.PutUint32(buf[sec+16:sec+20], 0x200)  // SizeOfRawData
	binary.LittleEndian.PutUint32(buf[sec+20:sec+24], 0x200)  // PointerToRawData

	// Import descriptor at file offset 0x200 (RVA 0x1000), DLL name at 0x240 (RVA 0x1040).
	// Go's debug/pe ImportedLibraries requires OriginalFirstThunk != 0 (or FirstThunk)
	// pointing inside the section.
	if importDLL != "" {
		binary.LittleEndian.PutUint32(buf[0x200+0:0x200+4], 0x1080)   // OriginalFirstThunk RVA
		binary.LittleEndian.PutUint32(buf[0x200+12:0x200+16], 0x1040) // Name RVA
		binary.LittleEndian.PutUint32(buf[0x200+16:0x200+20], 0x1080) // FirstThunk RVA
		copy(buf[0x240:], append([]byte(importDLL), 0))
	}
	return buf
}

func TestRapidOCRRequiresONNXRuntimeDLLWhenDynamicallyImported(t *testing.T) {
	dynDLL := buildMinimalPE64WithImport("onnxruntime.dll")
	staticDLL := buildMinimalPE64WithImport("KERNEL32.dll")

	makeZip := func(files map[string][]byte) (string, string) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, data := range files {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write(data)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "bundle.zip")
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		return p, hex.EncodeToString(sum[:])
	}

	// 1. Dynamically linked DLL WITHOUT onnxruntime.dll must be rejected on import and path resolution.
	zipMissingORT, sumMissingORT := makeZip(map[string][]byte{
		"RapidOcrOnnx.dll":           dynDLL,
		"ch_PP-OCRv4_det_infer.onnx": []byte("det"),
		"ch_PP-OCRv4_rec_infer.onnx": []byte("rec"),
		"ppocr_keys_v1.txt":          []byte("a\n"),
	})
	if _, err := ImportOfflineBundle(zipMissingORT, t.TempDir(), sumMissingORT); err == nil {
		t.Fatal("expected ImportOfflineBundle to reject dynamically linked RapidOcrOnnx.dll without onnxruntime.dll")
	}

	// Direct check on ResolveRapidOCRPaths / IsRapidOCRInstalled with integrity manifest.
	dataDir := t.TempDir()
	ocrDir := filepath.Join(dataDir, "ocr")
	if err := os.MkdirAll(ocrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeAttested := func(name string, data []byte, hashes map[string]string) {
		if err := os.WriteFile(filepath.Join(ocrDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(sum[:])
	}
	hashes := map[string]string{}
	writeAttested("RapidOcrOnnx.dll", dynDLL, hashes)
	writeAttested("ch_PP-OCRv4_det_infer.onnx", []byte("det"), hashes)
	writeAttested("ch_PP-OCRv4_rec_infer.onnx", []byte("rec"), hashes)
	writeAttested("ppocr_keys_v1.txt", []byte("a\n"), hashes)
	if err := writeRapidOCRManifest(ocrDir, hashes); err != nil {
		t.Fatal(err)
	}
	if IsRapidOCRInstalled(dataDir) {
		t.Fatal("IsRapidOCRInstalled must report false when RapidOcrOnnx.dll imports missing onnxruntime.dll")
	}
	// Dropping an unattested onnxruntime.dll without manifest entry must still fail.
	if err := os.WriteFile(filepath.Join(ocrDir, "onnxruntime.dll"), staticDLL, 0o644); err != nil {
		t.Fatal(err)
	}
	if IsRapidOCRInstalled(dataDir) {
		t.Fatal("IsRapidOCRInstalled must reject unattested onnxruntime.dll")
	}
	// Attesting onnxruntime.dll in manifest satisfies the requirement.
	writeAttested("onnxruntime.dll", staticDLL, hashes)
	if err := writeRapidOCRManifest(ocrDir, hashes); err != nil {
		t.Fatal(err)
	}
	if !IsRapidOCRInstalled(dataDir) {
		t.Fatal("IsRapidOCRInstalled must report true once attested onnxruntime.dll is present")
	}

	// 2. Statically linked RapidOcrOnnx.dll (no onnxruntime.dll import) succeeds without onnxruntime.dll.
	zipStatic, sumStatic := makeZip(map[string][]byte{
		"RapidOcrOnnx.dll":           staticDLL,
		"ch_PP-OCRv4_det_infer.onnx": []byte("det"),
		"ch_PP-OCRv4_rec_infer.onnx": []byte("rec"),
		"ppocr_keys_v1.txt":          []byte("a\n"),
	})
	staticDir := t.TempDir()
	if _, err := ImportOfflineBundle(zipStatic, staticDir, sumStatic); err != nil {
		t.Fatalf("static-linked RapidOcrOnnx.dll import failed: %v", err)
	}
	if !IsRapidOCRInstalled(staticDir) {
		t.Fatal("static-linked RapidOcrOnnx.dll should report installed without onnxruntime.dll")
	}
}
