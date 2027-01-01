package installer

import (
	"bytes"
	"compress/bzip2"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	udifKolySize       = 512
	udifMaxXMLLength   = 16 << 20
	udifSectorBytes    = 512
	udifMishHeaderSize = 204
	udifMishEntrySize  = 40
	udifBlockZero      = 0x00000000
	udifBlockRaw       = 0x00000001
	udifBlockIgnore    = 0x00000002
	udifBlockZlib      = 0x80000005
	udifBlockBzip2     = 0x80000006
	udifBlockComment   = 0x7ffffffe
	udifBlockEnd       = 0xffffffff
	fyRunInstallerCopy = "installer.img"
	fyRunInstallerMeta = "installer.img.meta"
)

type udifKoly struct {
	dataForkOffset uint64
	dataForkLength uint64
	xmlOffset      uint64
	xmlLength      uint64
	sectorCount    uint64
	digest         string
}

func readUDIFKoly(f *os.File) (udifKoly, bool, error) {
	st, err := f.Stat()
	if err != nil {
		return udifKoly{}, false, err
	}
	if st.Size() < udifKolySize {
		return udifKoly{}, false, nil
	}
	var buf [udifKolySize]byte
	if _, err := f.ReadAt(buf[:], st.Size()-udifKolySize); err != nil {
		return udifKoly{}, false, err
	}
	if string(buf[0:4]) != "koly" {
		return udifKoly{}, false, nil
	}
	ver := binary.BigEndian.Uint32(buf[4:8])
	hdrSize := binary.BigEndian.Uint32(buf[8:12])
	if ver != 4 || hdrSize != udifKolySize {
		return udifKoly{}, true, fmt.Errorf("unsupported UDIF DMG header (version=%d size=%d)", ver, hdrSize)
	}
	k := udifKoly{
		dataForkOffset: binary.BigEndian.Uint64(buf[24:32]),
		dataForkLength: binary.BigEndian.Uint64(buf[32:40]),
		xmlOffset:      binary.BigEndian.Uint64(buf[216:224]),
		xmlLength:      binary.BigEndian.Uint64(buf[224:232]),
		sectorCount:    binary.BigEndian.Uint64(buf[492:500]),
	}
	fileSize := uint64(st.Size())
	if k.xmlLength == 0 || k.xmlLength > udifMaxXMLLength || k.xmlOffset > fileSize || k.xmlLength > fileSize-k.xmlOffset {
		return udifKoly{}, true, errors.New("UDIF DMG XML plist table is out of bounds")
	}
	if k.sectorCount == 0 || k.sectorCount > (1<<40)/udifSectorBytes {
		return udifKoly{}, true, fmt.Errorf("invalid UDIF DMG sector count %d", k.sectorCount)
	}
	sum := sha256.Sum256(buf[:])
	k.digest = hex.EncodeToString(sum[:])
	return k, true, nil
}

// EnsureRawInstallerMedia returns a sector-aligned raw disk image path ready
// for FyRun NVMe attachment. Non-UDIF images (such as raw .img files) are
// returned unchanged. UDIF .dmg files are decompressed once into
// <vmDir>/installer.img and reused across restarts when unchanged.
func EnsureRawInstallerMedia(ctx context.Context, srcPath, vmDir string) (string, error) {
	src, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer src.Close()
	koly, isUDIF, err := readUDIFKoly(src)
	if err != nil {
		return "", fmt.Errorf("inspect installer DMG %s: %w", filepath.Base(srcPath), err)
	}
	if !isUDIF {
		return srcPath, nil
	}
	rawPath := filepath.Join(vmDir, fyRunInstallerCopy)
	metaPath := filepath.Join(vmDir, fyRunInstallerMeta)
	expectedBytes := int64(koly.sectorCount * udifSectorBytes)
	if cachedInstallerValid(rawPath, metaPath, koly.digest, expectedBytes) {
		return rawPath, nil
	}
	if err := convertUDIFToRaw(ctx, src, koly, vmDir); err != nil {
		return "", err
	}
	return rawPath, nil
}

func cachedInstallerValid(rawPath, metaPath, digest string, expectedBytes int64) bool {
	meta, err := os.ReadFile(metaPath)
	if err != nil || strings.TrimSpace(string(meta)) != digest {
		return false
	}
	st, err := os.Stat(rawPath)
	return err == nil && st.Mode().IsRegular() && st.Size() == expectedBytes
}

func convertUDIFToRaw(ctx context.Context, src *os.File, koly udifKoly, vmDir string) error {
	xmlBuf := make([]byte, koly.xmlLength)
	if _, err := src.ReadAt(xmlBuf, int64(koly.xmlOffset)); err != nil {
		return fmt.Errorf("read DMG plist: %w", err)
	}
	blobs, err := extractBlkxData(xmlBuf)
	if err != nil {
		return err
	}
	if len(blobs) == 0 {
		return errors.New("UDIF DMG contains no blkx partition blocks")
	}
	root, err := os.OpenRoot(vmDir)
	if err != nil {
		return err
	}
	defer root.Close()
	const tmpName = fyRunInstallerCopy + ".part"
	_ = root.Remove(tmpName)
	out, err := root.OpenFile(tmpName, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = out.Close()
			_ = root.Remove(tmpName)
		}
	}()
	totalBytes := int64(koly.sectorCount * udifSectorBytes)
	if err := out.Truncate(totalBytes); err != nil {
		return err
	}
	for _, blob := range blobs {
		if err := unpackMishTable(ctx, src, out, koly, blob); err != nil {
			return err
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpName, fyRunInstallerCopy); err != nil {
		return err
	}
	cleanup = false
	metaFile, err := root.OpenFile(fyRunInstallerMeta, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, wErr := io.WriteString(metaFile, koly.digest+"\n")
	return errors.Join(wErr, metaFile.Close())
}

func extractBlkxData(xmlBytes []byte) ([][]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	var (
		inBlkx     bool
		blkxDepth  int
		depth      int
		lastKey    string
		wantBlkx   bool
		wantData   bool
		mishTables [][]byte
	)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return mishTables, nil
		}
		if err != nil {
			return nil, fmt.Errorf("parse DMG plist XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch t.Name.Local {
			case "key":
				var key string
				if err := dec.DecodeElement(&key, &t); err != nil {
					return nil, err
				}
				depth--
				lastKey = key
				wantBlkx = !inBlkx && key == "blkx"
				wantData = inBlkx && key == "Data"
			case "array":
				if wantBlkx {
					inBlkx = true
					blkxDepth = depth
					wantBlkx = false
				}
			case "data":
				if wantData {
					var b64 string
					if err := dec.DecodeElement(&b64, &t); err != nil {
						return nil, err
					}
					depth--
					wantData = false
					clean := strings.Map(func(r rune) rune {
						if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
							return -1
						}
						return r
					}, b64)
					raw, err := base64.StdEncoding.DecodeString(clean)
					if err != nil {
						return nil, fmt.Errorf("decode DMG blkx data: %w", err)
					}
					mishTables = append(mishTables, raw)
				}
			default:
				if lastKey != "blkx" {
					wantBlkx = false
				}
			}
		case xml.EndElement:
			if inBlkx && depth == blkxDepth && t.Name.Local == "array" {
				inBlkx = false
			}
			depth--
		}
	}
}

func unpackMishTable(ctx context.Context, src, out *os.File, koly udifKoly, blob []byte) error {
	if len(blob) < udifMishHeaderSize || string(blob[0:4]) != "mish" {
		return errors.New("invalid UDIF mish block header")
	}
	baseSector := binary.BigEndian.Uint64(blob[8:16])
	baseDataOff := koly.dataForkOffset + binary.BigEndian.Uint64(blob[24:32])
	count := int(binary.BigEndian.Uint32(blob[200:204]))
	if udifMishHeaderSize+count*udifMishEntrySize > len(blob) {
		return errors.New("truncated UDIF mish entry table")
	}
	for i := range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := blob[udifMishHeaderSize+i*udifMishEntrySize:]
		entryType := binary.BigEndian.Uint32(e[0:4])
		if entryType == udifBlockEnd {
			return nil
		}
		if entryType == udifBlockComment || entryType == udifBlockZero || entryType == udifBlockIgnore {
			continue
		}
		relSector := binary.BigEndian.Uint64(e[8:16])
		secCount := binary.BigEndian.Uint64(e[16:24])
		compOff := binary.BigEndian.Uint64(e[24:32])
		compLen := binary.BigEndian.Uint64(e[32:40])
		dstSector := baseSector + relSector
		if secCount == 0 {
			continue
		}
		if dstSector > koly.sectorCount || secCount > koly.sectorCount-dstSector {
			return fmt.Errorf("UDIF chunk sector range [%d+%d] exceeds disk size %d", dstSector, secCount, koly.sectorCount)
		}
		if err := writeUDIFChunk(src, out, entryType, baseDataOff+compOff, compLen, dstSector*udifSectorBytes, secCount*udifSectorBytes); err != nil {
			return err
		}
	}
	return nil
}

func writeUDIFChunk(src, out *os.File, entryType uint32, srcOff, srcLen, dstOff, expectedOut uint64) error {
	sr := io.NewSectionReader(src, int64(srcOff), int64(srcLen))
	var reader io.Reader
	var closer io.Closer
	switch entryType {
	case udifBlockRaw:
		if srcLen != expectedOut {
			return fmt.Errorf("UDIF raw chunk size mismatch (%d != %d)", srcLen, expectedOut)
		}
		reader = sr
	case udifBlockZlib:
		zr, err := zlib.NewReader(sr)
		if err != nil {
			return fmt.Errorf("open UDIF zlib chunk: %w", err)
		}
		reader, closer = zr, zr
	case udifBlockBzip2:
		reader = bzip2.NewReader(sr)
	default:
		return fmt.Errorf("unsupported UDIF DMG compression type 0x%08x (recompress with `hdiutil convert -format UDZO`)", entryType)
	}
	if closer != nil {
		defer closer.Close()
	}
	if _, err := out.Seek(int64(dstOff), io.SeekStart); err != nil {
		return err
	}
	written, err := io.CopyN(out, reader, int64(expectedOut))
	if err != nil {
		return fmt.Errorf("unpack UDIF chunk (type=0x%08x): %w", entryType, err)
	}
	if uint64(written) != expectedOut {
		return fmt.Errorf("short UDIF chunk unpack (%d != %d)", written, expectedOut)
	}
	return nil
}
