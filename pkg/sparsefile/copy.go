// Package sparsefile provides sparse disk image operations.
package sparsefile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Copy copies srcPath to dstPath preserving holes via NTFS sparse
// file marking and zero-chunk skipping, committing atomically via a temporary
// file in dstPath's directory.
func Copy(ctx context.Context, srcPath, dstPath string) error {
	srcPath = strings.TrimSpace(srcPath)
	dstPath = strings.TrimSpace(dstPath)
	if srcPath == "" || dstPath == "" {
		return errors.New("source and destination paths are required")
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open source disk: %w", err)
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat source disk: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("source disk %q is a directory", srcPath)
	}
	totalSize := info.Size()

	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create destination directory: %w", err)
	}
	tmp, err := os.CreateTemp(dstDir, ".sparse-copy-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary disk copy: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := Mark(tmp); err != nil {
		return fmt.Errorf("mark sparse destination: %w", err)
	}
	if err := tmp.Truncate(totalSize); err != nil {
		return fmt.Errorf("size destination disk: %w", err)
	}

	const chunkSize = 1 << 20 // 1 MiB
	buf := make([]byte, chunkSize)
	var offset int64
	for offset < totalSize {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if !isAllZeroBytes(buf[:n]) {
				if _, werr := tmp.WriteAt(buf[:n], offset); werr != nil {
					return fmt.Errorf("write destination disk at %d: %w", offset, werr)
				}
			}
			offset += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("read source disk: %w", rerr)
		}
	}

	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync destination disk: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close destination disk: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("commit destination disk: %w", err)
	}
	committed = true
	return nil
}

func isAllZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
