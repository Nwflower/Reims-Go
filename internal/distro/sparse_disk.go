package distro

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	minSparseDiskBytes = 16 * 1024 * 1024 // 16 MiB
	sparseSectorBytes  = 512
)

// CreateSparseRawDisk creates a new 512-byte sector-aligned NTFS sparse RAW
// disk image at dstPath (zero physical clusters allocated until guest writes).
// It fails if dstPath already exists to avoid silently clobbering user data.
func CreateSparseRawDisk(dstPath string, sizeBytes int64) error {
	dstPath = strings.TrimSpace(dstPath)
	if dstPath == "" {
		return fmt.Errorf("sparse disk path is required")
	}
	if sizeBytes < minSparseDiskBytes {
		return fmt.Errorf("sparse disk size %d bytes is below minimum %d bytes", sizeBytes, minSparseDiskBytes)
	}
	if rem := sizeBytes % sparseSectorBytes; rem != 0 {
		sizeBytes += sparseSectorBytes - rem
	}
	if _, err := os.Stat(dstPath); err == nil {
		return fmt.Errorf("sparse disk %q already exists", dstPath)
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("create disk directory: %w", err)
	}

	tmpPath := dstPath + ".tmp"
	_ = os.Remove(tmpPath)
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("create temp sparse disk: %w", err)
	}
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	if err := setSparseFile(f); err != nil {
		cleanup()
		return fmt.Errorf("mark sparse disk: %w", err)
	}
	if err := f.Truncate(sizeBytes); err != nil {
		cleanup()
		return fmt.Errorf("size sparse disk to %d bytes: %w", sizeBytes, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close sparse disk: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("commit sparse disk: %w", err)
	}
	return nil
}
