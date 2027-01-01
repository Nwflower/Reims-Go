package installer

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestUnpackMishTableRejectsOverflowAndOutOfBounds(t *testing.T) {
	dir := t.TempDir()
	src, err := os.CreateTemp(dir, "src-*.dmg")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Write(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(dir, "out-*.img")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	koly := udifKoly{fileSize: 1024, sectorCount: 4}

	// 1. Huge count (0xFFFFFFFF) must fail cleanly without overflow or panic.
	mishMaxCount := make([]byte, udifMishHeaderSize+udifMishEntrySize)
	copy(mishMaxCount[0:4], "mish")
	binary.BigEndian.PutUint32(mishMaxCount[200:204], math.MaxUint32)
	if err := unpackMishTable(context.Background(), src, out, koly, mishMaxCount); err == nil {
		t.Fatal("expected error for count=0xFFFFFFFF")
	}

	// 2. baseSector + relSector uint64 wraparound must be rejected.
	mishWrap := make([]byte, udifMishHeaderSize+udifMishEntrySize)
	copy(mishWrap[0:4], "mish")
	binary.BigEndian.PutUint64(mishWrap[8:16], math.MaxUint64)
	binary.BigEndian.PutUint32(mishWrap[200:204], 1)
	e := mishWrap[udifMishHeaderSize:]
	binary.BigEndian.PutUint32(e[0:4], udifBlockRaw)
	binary.BigEndian.PutUint64(e[8:16], 1) // wraps MaxUint64+1 -> 0
	binary.BigEndian.PutUint64(e[16:24], 1)
	binary.BigEndian.PutUint64(e[24:32], 0)
	binary.BigEndian.PutUint64(e[32:40], 512)
	if err := unpackMishTable(context.Background(), src, out, koly, mishWrap); err == nil {
		t.Fatal("expected error for baseSector+relSector uint64 wraparound")
	}

	// 3. Source chunk range beyond fileSize must be rejected.
	mishOOB := make([]byte, udifMishHeaderSize+udifMishEntrySize)
	copy(mishOOB[0:4], "mish")
	binary.BigEndian.PutUint32(mishOOB[200:204], 1)
	e2 := mishOOB[udifMishHeaderSize:]
	binary.BigEndian.PutUint32(e2[0:4], udifBlockRaw)
	binary.BigEndian.PutUint64(e2[8:16], 0)
	binary.BigEndian.PutUint64(e2[16:24], 1)
	binary.BigEndian.PutUint64(e2[24:32], 900)
	binary.BigEndian.PutUint64(e2[32:40], 512)
	if err := unpackMishTable(context.Background(), src, out, koly, mishOOB); err == nil {
		t.Fatal("expected error for source range exceeding DMG file size")
	}
}

func TestEnsureRawInstallerMediaRebuildsWhenSameSizeDifferentDMGSelected(t *testing.T) {
	payloadA := bytes.Repeat([]byte("A"), 1024)
	payloadB := bytes.Repeat([]byte("B"), 1024)
	dmgA := buildSyntheticUDIFDMG(t, payloadA, udifBlockRaw)
	dmgB := buildSyntheticUDIFDMG(t, payloadB, udifBlockRaw)
	vmDir := t.TempDir()

	rawPath, err := EnsureRawInstallerMedia(context.Background(), dmgA, vmDir)
	if err != nil {
		t.Fatalf("first DMG: %v", err)
	}
	gotA, err := os.ReadFile(rawPath)
	if err != nil || !bytes.Equal(gotA, payloadA) {
		t.Fatalf("first unpacked bytes mismatch: err=%v", err)
	}

	// Second DMG has identical koly trailer and XML length, but different payload.
	rawPath2, err := EnsureRawInstallerMedia(context.Background(), dmgB, vmDir)
	if err != nil {
		t.Fatalf("second DMG: %v", err)
	}
	gotB, err := os.ReadFile(rawPath2)
	if err != nil || !bytes.Equal(gotB, payloadB) {
		t.Fatalf("cache reused stale installer.img instead of unpacking second DMG")
	}
}

func TestEnsureRawInstallerMediaConcurrentCalls(t *testing.T) {
	payload := bytes.Repeat([]byte("CONCURRENT-UDIF-PAYLOAD-SECTOR!!"), 128)
	pad := (udifSectorBytes - len(payload)%udifSectorBytes) % udifSectorBytes
	payload = append(payload, make([]byte, pad)...)
	dmgPath := buildSyntheticUDIFDMG(t, payload, udifBlockZlib)
	vmDir := t.TempDir()

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := EnsureRawInstallerMedia(context.Background(), dmgPath, vmDir)
			if err != nil {
				errs <- err
				return
			}
			got, err := os.ReadFile(p)
			if err != nil {
				errs <- err
				return
			}
			if !bytes.Equal(got, payload) {
				errs <- fmt.Errorf("corrupted unpacked installer.img (len %d)", len(got))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent EnsureRawInstallerMedia failed: %v", err)
	}
	entries, err := os.ReadDir(vmDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".part") {
			t.Fatalf("leftover temp file after concurrent extract: %s", e.Name())
		}
	}
}
