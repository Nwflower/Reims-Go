package installer

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

var (
	errProvisionUnsafeFile = errors.New("unsafe provisioning file")
	errProvisionChanged    = errors.New("provisioning file identity changed")

	// beforeFinishProvisionWipe is a test hook invoked after the old image has
	// been removed and before finish*ProvisionWipe acquires the state lock.
	beforeFinishProvisionWipe func()
)

// ProvisionFileState records the presence and filesystem identity of a path.
type ProvisionFileState struct {
	Exists bool
	Volume uint64
	File   uint64
}

type provisionWipeState struct {
	directory ProvisionFileState
	image     ProvisionFileState
}

func provisionMarkerExists(vmDir, name string) bool {
	return strings.TrimSpace(vmDir) != "" && provisionFileSize(vmDir, name) >= 0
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
// pins the resolved VM directory and verifies the image is an exclusive
// regular file (link count == 1) without following links inside it. If wiping an
// exclusive image fails (for example while QEMU holds the file open on
// Windows), a pending-wipe marker is written safely without following links.
func SecureRemoveProvisionImage(vmDir string) error {
	if strings.TrimSpace(vmDir) == "" {
		return nil
	}
	_, err := secureRemoveProvisionImageOS(vmDir, nil)
	return err
}

// SecureRemoveCheckedProvisionImage binds cleanup to the directory and image
// observed by the caller while holding the deletion locks.
func SecureRemoveCheckedProvisionImage(vmDir string, directory, image ProvisionFileState) error {
	_, err := WipeCheckedProvisionMedia(vmDir, directory, image)
	return err
}

// WipeCheckedProvisionMedia reports whether it removed the checked image or any markers on success.
func WipeCheckedProvisionMedia(vmDir string, directory, image ProvisionFileState) (bool, error) {
	return secureRemoveProvisionImageOS(vmDir, &provisionWipeState{directory: directory, image: image})
}
