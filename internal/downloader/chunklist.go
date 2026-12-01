package downloader

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
)

const (
	cnklMagic         = "CNKL"
	cnklHeaderSize    = 36
	cnklChunkEntryLen = 36 // uint32 LE size + [32]byte SHA-256
	cnklMethodSHA256  = 1
)

// ChunkSpec describes one independently verifiable chunk of a download.
type ChunkSpec struct {
	Index    int
	Offset   int64
	Size     int64
	HasHash  bool
	SHA256   [32]byte
}

// Chunklist is a parsed Apple CNKL integrity manifest (.integrityDataV1).
type Chunklist struct {
	Chunks    []ChunkSpec
	TotalSize int64
}

// ParseCNKL parses Apple's binary CNKL chunklist (InstallAssistant.pkg.integrityDataV1).
func ParseCNKL(data []byte) (*Chunklist, error) {
	if len(data) < cnklHeaderSize {
		return nil, fmt.Errorf("chunklist too short (%d bytes)", len(data))
	}
	if string(data[:4]) != cnklMagic {
		return nil, fmt.Errorf("unexpected chunklist magic %q", string(data[:4]))
	}
	hdrSize := binary.LittleEndian.Uint32(data[4:8])
	fileVer := data[8]
	chunkMethod := data[9]
	if hdrSize < cnklHeaderSize || uint64(hdrSize) > uint64(len(data)) {
		return nil, fmt.Errorf("invalid chunklist header size %d", hdrSize)
	}
	if fileVer != 1 {
		return nil, fmt.Errorf("unsupported chunklist version %d", fileVer)
	}
	if chunkMethod != cnklMethodSHA256 {
		return nil, fmt.Errorf("unsupported chunklist hash method %d", chunkMethod)
	}
	count := binary.LittleEndian.Uint64(data[12:20])
	chunkOff := binary.LittleEndian.Uint64(data[20:28])
	if count == 0 || count > 1<<20 {
		return nil, fmt.Errorf("invalid chunklist count %d", count)
	}
	need := chunkOff + count*cnklChunkEntryLen
	if need < chunkOff || need > uint64(len(data)) {
		return nil, fmt.Errorf("chunklist truncated: need %d bytes, have %d", need, len(data))
	}

	chunks := make([]ChunkSpec, 0, count)
	var offset int64
	for i := uint64(0); i < count; i++ {
		pos := chunkOff + i*cnklChunkEntryLen
		sz := int64(binary.LittleEndian.Uint32(data[pos : pos+4]))
		if sz <= 0 {
			return nil, fmt.Errorf("chunk %d has non-positive size %d", i, sz)
		}
		var hash [32]byte
		copy(hash[:], data[pos+4:pos+36])
		chunks = append(chunks, ChunkSpec{
			Index:   int(i),
			Offset:  offset,
			Size:    sz,
			HasHash: true,
			SHA256:  hash,
		})
		offset += sz
	}
	return &Chunklist{Chunks: chunks, TotalSize: offset}, nil
}

// FetchCNKL downloads and parses an Apple CNKL integrity manifest.
func FetchCNKL(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (*Chunklist, error) {
	if rawURL == "" {
		return nil, errors.New("empty integrity URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "reims-go")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch chunklist: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch chunklist: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("read chunklist: %w", err)
	}
	return ParseCNKL(raw)
}
