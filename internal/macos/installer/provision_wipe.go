package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var errProvisionUnsafeFile = errors.New("unsafe provisioning file")

func provisionMarkerExists(vmDir, name string) bool {
	if strings.TrimSpace(vmDir) == "" {
		return false
	}
	dirInfo, err := os.Lstat(filepath.Clean(vmDir))
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return false
	}
	st, err := os.Lstat(filepath.Join(vmDir, name))
	return err == nil && st.Mode().IsRegular()
}

func writeProvisionMarker(vmDir, name string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	_ = writeSafeProvisionMarker(vmDir, name)
}

func removeProvisionMarker(vmDir, name string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	_ = removeSafeProvisionMarker(vmDir, name)
}

func zeroFillFile(f *os.File, size int64) error {
	if size <= 0 {
		return nil
	}
	zeros := make([]byte, 64*1024)
	rem := size
	for rem > 0 {
		n := int64(len(zeros))
		if rem < n {
			n = rem
		}
		written, err := f.Write(zeros[:n])
		if err != nil {
			return fmt.Errorf("overwrite provisioning image: %w", err)
		}
		if written <= 0 {
			return fmt.Errorf("overwrite provisioning image: short write")
		}
		rem -= int64(written)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync wiped provisioning image: %w", err)
	}
	return nil
}

// SecureRemoveProvisionImage overwrites <vmDir>/.reims-go-provision.img with
// zeros and removes it so password hashes and per-VM tokens do not linger after
// finish_install or VM deletion. Before touching any marker or file data, it
// verifies that vmDir and the image are not symlinks/reparse points and that
// the image is an exclusive regular file (link count == 1). If wiping an
// exclusive image fails (for example while QEMU holds the file open on
// Windows), a pending-wipe marker is written safely without following links.
func SecureRemoveProvisionImage(vmDir string) error {
	if strings.TrimSpace(vmDir) == "" {
		return nil
	}
	return secureRemoveProvisionImageOS(vmDir)
}
