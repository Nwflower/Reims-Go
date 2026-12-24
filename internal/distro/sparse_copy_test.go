package distro

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCopySparseFilePreservesContentAndSize(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.raw")
	dst := filepath.Join(dir, "nested", "dst.raw")

	const total = 3 * (1 << 20) // 3 MiB: non-zero, all-zero hole, non-zero tail
	data := make([]byte, total)
	copy(data[0:4096], bytes.Repeat([]byte{0xAB}, 4096))
	copy(data[total-4096:], bytes.Repeat([]byte{0xCD}, 4096))
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := CopySparseFile(context.Background(), src, dst); err != nil {
		t.Fatalf("CopySparseFile: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read copied file: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("copied sparse file differs (got %d bytes, want %d)", len(got), len(data))
	}
}
