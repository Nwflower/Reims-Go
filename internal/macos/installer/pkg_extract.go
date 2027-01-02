package installer

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/ulikunitz/xz"
)

// appleHFSPlusGUID is Apple's HFS Plus GPT partition type
// (48465300-0000-11AA-AA11-00306543ECAC) in on-disk mixed-endian form.
var appleHFSPlusGUID = [16]byte{
	0x00, 0x53, 0x46, 0x48, 0x00, 0x00, 0xAA, 0x11,
	0xAA, 0x11, 0x00, 0x30, 0x65, 0x43, 0xEC, 0xAC,
}

// FindFileInHFSPlusImage locates a root-level file inside the first HFS Plus
// GPT partition of an offline installer disk image (as built by reims-util's
// src/image/hfsplus.rs). If f itself is a standalone XAR archive, returns 0.
func FindFileInHFSPlusImage(f *os.File, targetName string) (offset, size int64, err error) {
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil {
		return 0, 0, err
	}
	if string(magic[:]) == "xar!" {
		return 0, info.Size(), nil
	}

	// Read primary GPT header at LBA 1 (512 bytes).
	var gptHdr [512]byte
	if _, err := f.ReadAt(gptHdr[:], 512); err != nil {
		return 0, 0, fmt.Errorf("read GPT header: %w", err)
	}
	if string(gptHdr[0:8]) != "EFI PART" {
		return 0, 0, errors.New("image has no GPT header")
	}
	entriesLBA := binary.LittleEndian.Uint64(gptHdr[72:80])
	numEntries := binary.LittleEndian.Uint32(gptHdr[80:84])
	entrySize := binary.LittleEndian.Uint32(gptHdr[84:88])
	if entrySize < 128 || entrySize > 4096 || numEntries == 0 || numEntries > 1024 {
		return 0, 0, fmt.Errorf("invalid GPT table (entries=%d size=%d)", numEntries, entrySize)
	}

	var partStart int64 = -1
	entryBuf := make([]byte, entrySize)
	for i := uint32(0); i < numEntries; i++ {
		pos := int64(entriesLBA)*512 + int64(i)*int64(entrySize)
		if _, err := f.ReadAt(entryBuf, pos); err != nil {
			return 0, 0, err
		}
		if bytes.Equal(entryBuf[0:16], appleHFSPlusGUID[:]) {
			firstLBA := binary.LittleEndian.Uint64(entryBuf[32:40])
			partStart = int64(firstLBA) * 512
			break
		}
	}
	if partStart < 0 {
		return 0, 0, errors.New("no HFS Plus partition found in image")
	}

	// HFSPlusVolumeHeader starts 1024 bytes into the partition.
	var vh [512]byte
	if _, err := f.ReadAt(vh[:], partStart+1024); err != nil {
		return 0, 0, fmt.Errorf("read HFS+ volume header: %w", err)
	}
	if string(vh[0:2]) != "H+" {
		return 0, 0, fmt.Errorf("unexpected HFS+ signature %q", string(vh[0:2]))
	}
	blockSize := int64(binary.BigEndian.Uint32(vh[40:44]))
	if blockSize == 0 || blockSize > 1<<20 || blockSize%512 != 0 {
		return 0, 0, fmt.Errorf("invalid HFS+ block size %d", blockSize)
	}

	// Catalog file HFSPlusForkData sits at offset 272 in the volume header.
	catStartBlock := int64(binary.BigEndian.Uint32(vh[272+16 : 272+20]))
	catBlockCount := int64(binary.BigEndian.Uint32(vh[272+20 : 272+24]))
	if catBlockCount == 0 {
		return 0, 0, errors.New("HFS+ catalog file is empty")
	}
	catBase := partStart + catStartBlock*blockSize

	// Read B-Tree header node (first 512 bytes suffice for descriptor + header record).
	var btHdr [512]byte
	if _, err := f.ReadAt(btHdr[:], catBase); err != nil {
		return 0, 0, fmt.Errorf("read HFS+ catalog header: %w", err)
	}
	nodeSize := int64(binary.BigEndian.Uint16(btHdr[32:34]))
	firstLeaf := binary.BigEndian.Uint32(btHdr[24:28])
	totalNodes := binary.BigEndian.Uint32(btHdr[36:40])
	if nodeSize < 512 || firstLeaf == 0 {
		return 0, 0, errors.New("HFS+ catalog has no leaf nodes")
	}

	nodeBuf := make([]byte, nodeSize)
	curNode := firstLeaf
	for steps := uint32(0); curNode != 0 && steps < totalNodes && steps < 4096; steps++ {
		if _, err := f.ReadAt(nodeBuf, catBase+int64(curNode)*nodeSize); err != nil {
			return 0, 0, err
		}
		fLink := binary.BigEndian.Uint32(nodeBuf[0:4])
		kind := int8(nodeBuf[8])
		numRecs := int(binary.BigEndian.Uint16(nodeBuf[10:12]))
		if kind != -1 || numRecs > int(nodeSize)/2 {
			break
		}
		for r := 0; r < numRecs; r++ {
			offPos := int(nodeSize) - 2 - 2*r
			recOff := int(binary.BigEndian.Uint16(nodeBuf[offPos : offPos+2]))
			if recOff+8 > int(nodeSize) {
				continue
			}
			keyLen := int(binary.BigEndian.Uint16(nodeBuf[recOff : recOff+2]))
			if keyLen < 6 || recOff+2+keyLen > int(nodeSize) {
				continue
			}
			parentID := binary.BigEndian.Uint32(nodeBuf[recOff+2 : recOff+6])
			nameChars := int(binary.BigEndian.Uint16(nodeBuf[recOff+6 : recOff+8]))
			if parentID != 2 || 6+2*nameChars > keyLen {
				continue
			}
			u16 := make([]uint16, nameChars)
			for i := 0; i < nameChars; i++ {
				u16[i] = binary.BigEndian.Uint16(nodeBuf[recOff+8+2*i : recOff+10+2*i])
			}
			name := string(utf16.Decode(u16))
			if !strings.EqualFold(name, targetName) {
				continue
			}
			// Catalog record starts right after key (padded to 2-byte boundary).
			dataOff := recOff + 2 + keyLen
			if dataOff%2 != 0 {
				dataOff++
			}
			if dataOff+168 > int(nodeSize) {
				return 0, 0, errors.New("truncated HFS+ file record")
			}
			recType := binary.BigEndian.Uint16(nodeBuf[dataOff : dataOff+2])
			if recType != 2 { // kHFSPlusFileRecord
				continue
			}
			// Data fork is at +88 inside HFSPlusCatalogFile.
			forkOff := dataOff + 88
			logicalSize := int64(binary.BigEndian.Uint64(nodeBuf[forkOff : forkOff+8]))
			startBlock := int64(binary.BigEndian.Uint32(nodeBuf[forkOff+16 : forkOff+20]))
			off := partStart + startBlock*blockSize
			blocks := int64(binary.BigEndian.Uint32(nodeBuf[forkOff+20 : forkOff+24]))
			if off < partStart || off > info.Size() || logicalSize < 0 || logicalSize > info.Size()-off || logicalSize > blocks*blockSize {
				return 0, 0, errors.New("invalid or fragmented HFS+ data fork")
			}
			return off, logicalSize, nil
		}
		curNode = fLink
	}
	return 0, 0, fmt.Errorf("%s not found in HFS+ root folder", targetName)
}

type xarTOC struct {
	Files []xarFile `xml:"toc>file"`
}

type xarFile struct {
	Name  string    `xml:"name"`
	Type  string    `xml:"type"`
	Data  *xarData  `xml:"data"`
	Files []xarFile `xml:"file"`
}

type xarData struct {
	Offset int64 `xml:"offset"`
	Length int64 `xml:"length"`
	Size   int64 `xml:"size"`
}

func findXARPayload(files []xarFile) *xarData {
	var best *xarData
	var walk func([]xarFile)
	walk = func(list []xarFile) {
		for i := range list {
			f := &list[i]
			if f.Name == "Payload" && f.Data != nil && f.Data.Length > 0 {
				if best == nil || f.Data.Length > best.Length {
					best = f.Data
				}
			}
			if len(f.Files) > 0 {
				walk(f.Files)
			}
		}
	}
	walk(files)
	return best
}

// ExtractPkgPayloadToTar extracts the Payload CPIO archive from a macOS
// InstallAssistant.pkg (XAR + PBZX/XZ/gzip + CPIO) directly into a POSIX tar
// stream, preserving executable modes and symlinks for macOS Recovery.
func ExtractPkgPayloadToTar(r io.ReaderAt, pkgOffset, pkgSize int64, tarOut io.Writer) error {
	var hdr [28]byte
	if _, err := r.ReadAt(hdr[:], pkgOffset); err != nil {
		return fmt.Errorf("read XAR header: %w", err)
	}
	if string(hdr[0:4]) != "xar!" {
		return fmt.Errorf("not a XAR archive (magic %x)", hdr[0:4])
	}
	hdrSize := int64(binary.BigEndian.Uint16(hdr[4:6]))
	tocCompLen := int64(binary.BigEndian.Uint64(hdr[8:16]))
	if hdrSize < 28 || tocCompLen <= 0 || tocCompLen > 64<<20 {
		return fmt.Errorf("invalid XAR TOC length %d", tocCompLen)
	}

	zr, err := zlib.NewReader(io.NewSectionReader(r, pkgOffset+hdrSize, tocCompLen))
	if err != nil {
		return fmt.Errorf("decompress XAR TOC: %w", err)
	}
	defer zr.Close()
	tocBytes, err := io.ReadAll(io.LimitReader(zr, 64<<20))
	if err != nil {
		return fmt.Errorf("read XAR TOC: %w", err)
	}

	var toc xarTOC
	if err := xml.Unmarshal(tocBytes, &toc); err != nil {
		return fmt.Errorf("parse XAR TOC XML: %w", err)
	}
	payload := findXARPayload(toc.Files)
	if payload == nil {
		return errors.New("XAR package has no Payload entry")
	}
	heapBase := pkgOffset + hdrSize + tocCompLen
	if payload.Offset+payload.Length > pkgSize {
		return errors.New("XAR Payload exceeds package bounds")
	}

	sec := io.NewSectionReader(r, heapBase+payload.Offset, payload.Length)
	cpioReader, closeFn, err := openPayloadStream(sec)
	if err != nil {
		return err
	}
	defer closeFn()

	return cpioToTar(cpioReader, tarOut)
}

func openPayloadStream(r io.Reader) (io.Reader, func(), error) {
	br := bufio.NewReaderSize(r, 64*1024)
	magic, err := br.Peek(6)
	if err != nil {
		return nil, nil, fmt.Errorf("peek payload magic: %w", err)
	}
	switch {
	case bytes.Equal(magic[:4], []byte("pbzx")):
		pr := newPBZXReader(br)
		return pr, pr.Close, nil
	case magic[0] == 0x1f && magic[1] == 0x8b:
		gr, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("open gzip payload: %w", err)
		}
		return gr, func() { _ = gr.Close() }, nil
	case bytes.Equal(magic[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		xr, err := xz.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("open xz payload: %w", err)
		}
		return xr, func() {}, nil
	case bytes.Equal(magic[:6], []byte("070707")):
		return br, func() {}, nil
	default:
		return nil, nil, fmt.Errorf("unsupported Payload compression magic %x", magic)
	}
}

// Apple payloads use 16 MiB chunks. Allow up to 32 MiB per stored or decoded
// chunk, and limit how many chunks can hold buffers at the same time.
const maxPBZXChunkBytes = 32 << 20

// pbzxReader decodes Apple's PBZX chunked stream into a contiguous CPIO stream,
// decompressing independent XZ chunks concurrently across bounded workers while
// preserving strict sequential chunk order.
type pbzxReader struct {
	src     io.Reader
	started bool
	cur     *bytes.Reader
	results chan chan pbzxChunkResult
	slots   chan struct{}
	cancel  chan struct{}
	once    sync.Once
}

type pbzxChunkResult struct {
	data []byte
	err  error
}

func newPBZXReader(src io.Reader) *pbzxReader {
	return &pbzxReader{
		src:    src,
		cancel: make(chan struct{}),
	}
}

func (p *pbzxReader) Close() {
	p.once.Do(func() {
		close(p.cancel)
	})
}

func (p *pbzxReader) start() error {
	var head [12]byte // "pbzx" (4) + flags (8)
	if _, err := io.ReadFull(p.src, head[:]); err != nil {
		return fmt.Errorf("read pbzx header: %w", err)
	}
	if string(head[:4]) != "pbzx" {
		return errors.New("invalid pbzx header")
	}
	workers := min(max(runtime.GOMAXPROCS(0), 1), 4)
	p.results = make(chan chan pbzxChunkResult, workers)
	p.slots = make(chan struct{}, workers)

	go func() {
		defer close(p.results)
		for {
			select {
			case <-p.cancel:
				return
			case p.slots <- struct{}{}:
			}
			data, decodedLen, err := p.readChunk()
			switch {
			case err == io.EOF:
				return
			case err == nil && len(data) == 0:
				<-p.slots
				continue
			}
			ch := make(chan pbzxChunkResult, 1)
			select {
			case p.results <- ch:
			case <-p.cancel:
				return
			}
			if err != nil {
				ch <- pbzxChunkResult{err: err}
				return
			}
			if len(data) == decodedLen {
				ch <- pbzxChunkResult{data: data}
				continue
			}
			go func() {
				decoded, err := decodePBZXXZChunk(data, decodedLen)
				ch <- pbzxChunkResult{data: decoded, err: err}
			}()
		}
	}()
	p.started = true
	return nil
}

func (p *pbzxReader) readChunk() ([]byte, int, error) {
	var header [16]byte
	if _, err := io.ReadFull(p.src, header[:]); err != nil {
		if err == io.EOF {
			return nil, 0, io.EOF
		}
		return nil, 0, fmt.Errorf("read pbzx chunk header: %w", err)
	}
	decodedLen := binary.BigEndian.Uint64(header[:8])
	storedLen := binary.BigEndian.Uint64(header[8:])
	if storedLen > maxPBZXChunkBytes || decodedLen > maxPBZXChunkBytes ||
		(storedLen == 0) != (decodedLen == 0) {
		return nil, 0, fmt.Errorf("invalid pbzx chunk lengths: stored %d, decoded %d", storedLen, decodedLen)
	}
	data := make([]byte, int(storedLen))
	if _, err := io.ReadFull(p.src, data); err != nil {
		return nil, 0, fmt.Errorf("read pbzx chunk: %w", err)
	}
	return data, int(decodedLen), nil
}

func decodePBZXXZChunk(data []byte, decodedLen int) ([]byte, error) {
	xr, err := xz.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode pbzx xz chunk: %w", err)
	}
	decoded := make([]byte, decodedLen)
	if _, err := io.ReadFull(xr, decoded); err != nil {
		return nil, fmt.Errorf("read pbzx xz chunk: %w", err)
	}
	var extra [1]byte
	if _, err := io.ReadFull(xr, extra[:]); err != io.EOF {
		if err == nil {
			return nil, errors.New("pbzx xz chunk exceeds declared decoded length")
		}
		return nil, fmt.Errorf("finish reading pbzx xz chunk: %w", err)
	}
	return decoded, nil
}

func (p *pbzxReader) Read(buf []byte) (int, error) {
	if !p.started {
		if err := p.start(); err != nil {
			return 0, err
		}
	}
	for {
		if p.cur != nil {
			n, err := p.cur.Read(buf)
			if n > 0 {
				return n, nil
			}
			if err == io.EOF {
				p.cur = nil
				// Keep the slot until the caller has consumed the chunk.
				<-p.slots
				continue
			}
			return 0, err
		}
		ch, ok := <-p.results
		if !ok {
			return 0, io.EOF
		}
		res := <-ch
		if res.err != nil {
			p.Close()
			return 0, res.err
		}
		p.cur = bytes.NewReader(res.data)
	}
}

// cpioToTar converts a POSIX ODC CPIO ("070707") stream into a PAX tar archive.
func cpioToTar(r io.Reader, out io.Writer) error {
	tw := tar.NewWriter(out)
	var hdr [76]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("read cpio header: %w", err)
		}
		if string(hdr[0:6]) != "070707" {
			return fmt.Errorf("unsupported cpio magic %q (expected 070707)", string(hdr[0:6]))
		}
		mode, err := strconv.ParseInt(string(hdr[18:24]), 8, 64)
		if err != nil {
			return fmt.Errorf("parse cpio mode: %w", err)
		}
		mtime, _ := strconv.ParseInt(string(hdr[48:59]), 8, 64)
		nameSize, err := strconv.ParseInt(string(hdr[59:65]), 8, 64)
		if err != nil {
			return fmt.Errorf("parse cpio namesize: %w", err)
		}
		fileSize, err := strconv.ParseInt(string(hdr[65:76]), 8, 64)
		if err != nil {
			return fmt.Errorf("parse cpio filesize: %w", err)
		}
		nameBuf := make([]byte, nameSize)
		if _, err := io.ReadFull(r, nameBuf); err != nil {
			return fmt.Errorf("read cpio name: %w", err)
		}
		name := strings.TrimRight(string(nameBuf), "\x00")
		if name == "TRAILER!!!" {
			break
		}
		name = strings.TrimPrefix(name, "./")
		name = strings.TrimPrefix(name, "/")
		if name == "" || name == "." {
			if fileSize > 0 {
				if _, err := io.CopyN(io.Discard, r, fileSize); err != nil {
					return err
				}
			}
			continue
		}

		fileType := mode & 0o170000
		perm := mode & 0o7777
		th := &tar.Header{
			Name: name,
			Mode: perm,
		}
		if mtime > 0 {
			th.ModTime = th.ModTime.Add(0)
		}
		switch fileType {
		case 0o040000: // directory
			th.Typeflag = tar.TypeDir
			if !strings.HasSuffix(th.Name, "/") {
				th.Name += "/"
			}
			if err := tw.WriteHeader(th); err != nil {
				return err
			}
			if fileSize > 0 {
				if _, err := io.CopyN(io.Discard, r, fileSize); err != nil {
					return err
				}
			}
		case 0o120000: // symlink
			linkBuf := make([]byte, fileSize)
			if _, err := io.ReadFull(r, linkBuf); err != nil {
				return err
			}
			th.Typeflag = tar.TypeSymlink
			th.Linkname = string(linkBuf)
			if err := tw.WriteHeader(th); err != nil {
				return err
			}
		case 0o100000: // regular file
			th.Typeflag = tar.TypeReg
			th.Size = fileSize
			if err := tw.WriteHeader(th); err != nil {
				return err
			}
			if fileSize > 0 {
				if _, err := io.CopyN(tw, r, fileSize); err != nil {
					return err
				}
			}
		default:
			if fileSize > 0 {
				if _, err := io.CopyN(io.Discard, r, fileSize); err != nil {
					return err
				}
			}
		}
	}
	return tw.Close()
}
