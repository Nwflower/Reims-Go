package downloader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/atomicfile"
)

type resumeState struct {
	URL        string `json:"url"`
	DestOffset int64  `json:"dest_offset"`
	TotalSize  int64  `json:"total_size"`
	ChunkCount int    `json:"chunk_count"`
	Done       []bool `json:"done"`
}

func statePath(destPath string) string {
	return filepath.Join(filepath.Dir(destPath), "."+filepath.Base(destPath)+".reims-dl.json")
}

// DiscardPartial removes the checkpoint before deleting the payload it tracks.
func DiscardPartial(destPath string) error {
	for _, path := range []string{statePath(destPath), destPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("discard download partial: %w", err)
		}
	}
	return nil
}

// PrepareHTTPResume removes a parallel partial before a sequential client
// treats the file's length as a contiguous download offset.
func PrepareHTTPResume(destPath string) error {
	if _, err := os.Stat(statePath(destPath)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("check download checkpoint: %w", err)
	}
	return DiscardPartial(destPath)
}

func loadResumeState(destPath, rawURL string, destOffset, totalSize int64, chunkCount int) []bool {
	raw, err := os.ReadFile(statePath(destPath))
	if err != nil {
		return nil
	}
	var st resumeState
	if json.Unmarshal(raw, &st) != nil {
		return nil
	}
	if st.URL != rawURL || st.DestOffset != destOffset || st.TotalSize != totalSize || st.ChunkCount != chunkCount || len(st.Done) != chunkCount {
		return nil
	}
	return st.Done
}

func saveResumeState(destPath, rawURL string, destOffset, totalSize int64, done []bool) {
	st := resumeState{
		URL:        rawURL,
		DestOffset: destOffset,
		TotalSize:  totalSize,
		ChunkCount: len(done),
		Done:       done,
	}
	raw, err := json.Marshal(st)
	if err != nil {
		log.Printf("[downloader] marshal resume state failed (%s): %v", destPath, err)
		return
	}
	if err := atomicfile.Write(statePath(destPath), raw, 0o644); err != nil {
		log.Printf("[downloader] save resume state failed (%s): %v", destPath, err)
	}
}

func scanVerifiedPrefix(ctx context.Context, f *os.File, destOffset int64, chunks []ChunkSpec, doneMask []bool) {
	buf := make([]byte, 0)
	for i, ch := range chunks {
		if ctx.Err() != nil || !ch.HasHash {
			return
		}
		if int64(cap(buf)) < ch.Size {
			buf = make([]byte, ch.Size)
		} else {
			buf = buf[:ch.Size]
		}
		n, err := f.ReadAt(buf, destOffset+ch.Offset)
		if err != nil || int64(n) != ch.Size {
			return
		}
		if sha256.Sum256(buf) != ch.SHA256 {
			// Stop at first unverified chunk for prefix scan (matches reims-util sequential layout).
			return
		}
		doneMask[i] = true
	}
}

func verifyRegionSHA256(f *os.File, offset, size int64, want string) error {
	h := sha256.New()
	r := io.NewSectionReader(f, offset, size)
	if _, err := io.CopyBuffer(h, r, make([]byte, 256*1024)); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, strings.TrimSpace(want)) {
		return fmt.Errorf("SHA-256 mismatch (expected %s, got %s)", want, got)
	}
	return nil
}
