package app

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/xml"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

// buildMiniXAR constructs a minimal XAR archive (the IPSW container format)
// holding the given named payloads so the firmware extractor can be tested
// without a multi-GB real IPSW. The TOC is zlib-compressed; payloads are raw
// (uncompressed) bytes laid out contiguously in the heap.
func buildMiniXAR(t *testing.T, files map[string][]byte) []byte {
	t.Helper()

	// Lay out payloads in the heap and record offsets.
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	var heap bytes.Buffer
	offsets := map[string][2]int64{}
	for _, n := range names {
		offsets[n] = [2]int64{int64(heap.Len()), int64(len(files[n]))}
		heap.Write(files[n])
	}

	// Build the TOC XML with real offsets, matching the XAR schema the
	// extractor parses (root <toc> with <file> children).
	type fileNode struct {
		Name string       `xml:"name"`
		Type string       `xml:"type"`
		Data *xarDataNode `xml:"data"`
	}
	type tocRoot struct {
		XMLName xml.Name   `xml:"toc"`
		Files   []fileNode `xml:"file"`
	}
	var root tocRoot
	for _, n := range names {
		off, ln := offsets[n][0], offsets[n][1]
		root.Files = append(root.Files, fileNode{
			Name: n,
			Type: "file",
			Data: &xarDataNode{Offset: off, Length: ln, Size: ln},
		})
	}

	var tocXML bytes.Buffer
	if err := xml.NewEncoder(&tocXML).Encode(root); err != nil {
		t.Fatal(err)
	}

	var tocComp bytes.Buffer
	zw := zlib.NewWriter(&tocComp)
	if _, err := zw.Write(tocXML.Bytes()); err != nil {
		t.Fatal(err)
	}
	_ = zw.Close()

	var buf bytes.Buffer
	hdr := make([]byte, 28)
	copy(hdr[0:4], "xar!")
	binary.BigEndian.PutUint16(hdr[4:6], 28)                     // header size
	binary.BigEndian.PutUint64(hdr[8:16], uint64(tocComp.Len())) // TOC length
	buf.Write(hdr)
	buf.Write(tocComp.Bytes())
	buf.Write(heap.Bytes())
	return buf.Bytes()
}

// xarDataNode mirrors the <data> element of a XAR TOC entry.
type xarDataNode struct {
	Offset int64 `xml:"offset"`
	Length int64 `xml:"length"`
	Size   int64 `xml:"size"`
}

// TestIOSExtractFirmwareFromMiniXAR verifies the XAR TOC parsing and payload
// extraction used by the iOS firmware boot path.
func TestIOSExtractFirmwareFromMiniXAR(t *testing.T) {
	dir := t.TempDir()
	ipswPath := filepath.Join(dir, "iPhone16,1_18.5_Restore.ipsw")
	kernelData := []byte("MZfake-kernel-bytes")
	ramdiskData := []byte("ramdisk-dmg-bytes")
	archive := buildMiniXAR(t, map[string][]byte{
		"kernelcache": kernelData,
		"ramdisk":     ramdiskData,
	})
	if err := os.WriteFile(ipswPath, archive, 0o644); err != nil {
		t.Fatal(err)
	}

	vmDir := filepath.Join(dir, "vm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := linuxVMConfig{Image: "ios-iphone16-18.5-restore", ISO: ipswPath}
	cfg := config.Config{DataRoot: dir}

	kernelPath, initrdPath, err := linuxIOSExtractFirmware(vmDir, cfg, conf)
	if err != nil {
		t.Fatalf("extract firmware: %v", err)
	}

	gotKernel, err := os.ReadFile(kernelPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotKernel, kernelData) {
		t.Errorf("kernel mismatch: got %q want %q", gotKernel, kernelData)
	}
	gotRamdisk, err := os.ReadFile(initrdPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRamdisk, ramdiskData) {
		t.Errorf("ramdisk mismatch: got %q want %q", gotRamdisk, ramdiskData)
	}
}

// TestIOSExtractFirmwareMissingKernel ensures a clear error when the IPSW has
// no kernel entry.
func TestIOSExtractFirmwareMissingKernel(t *testing.T) {
	dir := t.TempDir()
	ipswPath := filepath.Join(dir, "bad.ipsw")
	archive := buildMiniXAR(t, map[string][]byte{"ramdisk": []byte("x")})
	if err := os.WriteFile(ipswPath, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	vmDir := filepath.Join(dir, "vm")
	_ = os.MkdirAll(vmDir, 0o755)
	_, _, err := linuxIOSExtractFirmware(vmDir, config.Config{DataRoot: dir}, linuxVMConfig{Image: "x", ISO: ipswPath})
	if err == nil {
		t.Fatal("expected error when kernel missing")
	}
}
