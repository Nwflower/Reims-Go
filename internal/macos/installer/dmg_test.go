package installer

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildSyntheticUDIFDMG(t *testing.T, payload []byte, blockType uint32) string {
	t.Helper()
	if len(payload)%udifSectorBytes != 0 {
		t.Fatalf("payload must be sector aligned")
	}
	totalSectors := uint64(len(payload) / udifSectorBytes)
	var dataFork []byte
	switch blockType {
	case udifBlockRaw:
		dataFork = append([]byte(nil), payload...)
	case udifBlockZlib:
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		if _, err := zw.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		dataFork = zbuf.Bytes()
	default:
		dataFork = []byte("unsupported")
	}

	mish := make([]byte, udifMishHeaderSize+2*udifMishEntrySize)
	copy(mish[0:4], "mish")
	binary.BigEndian.PutUint64(mish[8:16], 0)
	binary.BigEndian.PutUint64(mish[16:24], totalSectors)
	binary.BigEndian.PutUint64(mish[24:32], 0)
	binary.BigEndian.PutUint32(mish[200:204], 2)

	e0 := mish[udifMishHeaderSize:]
	binary.BigEndian.PutUint32(e0[0:4], blockType)
	binary.BigEndian.PutUint64(e0[8:16], 0)
	binary.BigEndian.PutUint64(e0[16:24], totalSectors)
	binary.BigEndian.PutUint64(e0[24:32], 0)
	binary.BigEndian.PutUint64(e0[32:40], uint64(len(dataFork)))

	e1 := mish[udifMishHeaderSize+udifMishEntrySize:]
	binary.BigEndian.PutUint32(e1[0:4], udifBlockEnd)

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>resource-fork</key><dict><key>blkx</key><array>
<dict><key>Data</key><data>%s</data></dict>
</array></dict></dict></plist>`, base64.StdEncoding.EncodeToString(mish))

	var koly [udifKolySize]byte
	copy(koly[0:4], "koly")
	binary.BigEndian.PutUint32(koly[4:8], 4)
	binary.BigEndian.PutUint32(koly[8:12], udifKolySize)
	binary.BigEndian.PutUint64(koly[24:32], 0)
	binary.BigEndian.PutUint64(koly[32:40], uint64(len(dataFork)))
	binary.BigEndian.PutUint64(koly[216:224], uint64(len(dataFork)))
	binary.BigEndian.PutUint64(koly[224:232], uint64(len(plist)))
	binary.BigEndian.PutUint64(koly[492:500], totalSectors)

	out := make([]byte, 0, len(dataFork)+len(plist)+len(koly))
	out = append(out, dataFork...)
	out = append(out, plist...)
	out = append(out, koly[:]...)

	dmgPath := filepath.Join(t.TempDir(), "test.dmg")
	if err := os.WriteFile(dmgPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return dmgPath
}

func TestEnsureRawInstallerMediaZlibAndCache(t *testing.T) {
	payload := bytes.Repeat([]byte("TAHOE-RECOVERY-SECTOR!"), 64)
	pad := (udifSectorBytes - len(payload)%udifSectorBytes) % udifSectorBytes
	payload = append(payload, make([]byte, pad)...)

	dmgPath := buildSyntheticUDIFDMG(t, payload, udifBlockZlib)
	vmDir := t.TempDir()

	gotPath, err := EnsureRawInstallerMedia(context.Background(), dmgPath, vmDir)
	if err != nil {
		t.Fatalf("EnsureRawInstallerMedia: %v", err)
	}
	if gotPath != filepath.Join(vmDir, fyRunInstallerCopy) {
		t.Fatalf("got %q, want installer.img in vmDir", gotPath)
	}
	gotBytes, err := os.ReadFile(gotPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("unpacked raw bytes mismatch (len %d vs %d)", len(gotBytes), len(payload))
	}
	info1, err := os.Stat(gotPath)
	if err != nil {
		t.Fatal(err)
	}
	// Second call reuses cached installer.img without rewriting.
	gotPath2, err := EnsureRawInstallerMedia(context.Background(), dmgPath, vmDir)
	if err != nil || gotPath2 != gotPath {
		t.Fatalf("cached call failed: %q %v", gotPath2, err)
	}
	info2, err := os.Stat(gotPath2)
	if err != nil || !info1.ModTime().Equal(info2.ModTime()) {
		t.Fatalf("expected cached file reuse without rewrite")
	}
}

func TestEnsureRawInstallerMediaPassthroughAndUnsupportedCodec(t *testing.T) {
	rawPath := filepath.Join(t.TempDir(), "offline.img")
	if err := os.WriteFile(rawPath, make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := EnsureRawInstallerMedia(context.Background(), rawPath, t.TempDir())
	if err != nil || got != rawPath {
		t.Fatalf("non-UDIF image should pass through unchanged: got=%q err=%v", got, err)
	}

	lzfseDMG := buildSyntheticUDIFDMG(t, make([]byte, 1024), 0x80000008)
	if _, err := EnsureRawInstallerMedia(context.Background(), lzfseDMG, t.TempDir()); err == nil || !strings.Contains(err.Error(), "0x80000008") {
		t.Fatalf("expected unsupported compression error, got %v", err)
	}
}
