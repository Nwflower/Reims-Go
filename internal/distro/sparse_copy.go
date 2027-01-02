package distro

import (
	"context"
	"os"

	"github.com/Nwflower/reims-go/pkg/sparsefile"
)

func setSparseFile(f *os.File) error { return sparsefile.Mark(f) }

// CopySparseFile copies a disk image, preserving sparse regions.
func CopySparseFile(ctx context.Context, srcPath, dstPath string) error {
	return sparsefile.Copy(ctx, srcPath, dstPath)
}
