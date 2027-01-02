package arm64driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/pkg/sparsefile"
)

const firstBootDisk = ".eacs-seed.img"

var errInterruptedFirstBoot = errors.New("ARM64 first boot was interrupted before Data was created")

// On NTFS the restore helper cannot clone its raw disk. Keep the sealed
// system sparse and private to this VM until the helper confirms Data is ready.
func saveFirstBootDisk(ctx context.Context, dir string) error {
	if err := sparsefile.Copy(ctx, filepath.Join(dir, "disk.img"), filepath.Join(dir, firstBootDisk)); err != nil {
		return fmt.Errorf("save temporary ARM64 first-boot disk: %w", err)
	}
	return nil
}

// Only the helper can declare a boot unrecoverable. Never roll back a disk
// on ordinary shutdown, helper failure or an imported/reconfigured VM.
// The caller holds the VM lock and has verified the process is stopped.
func recoverFirstBoot(ctx context.Context, dir string, p Profile, cause error) error {
	if !errors.Is(cause, errInterruptedFirstBoot) || p.InstallState == nil || !p.InstallState.NeedsEACS || p.Disk != "disk.img" || p.Aux != "aux.img.trimmed" {
		return cause
	}
	seed := filepath.Join(dir, firstBootDisk)
	info, err := os.Lstat(seed)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return cause
	}
	disk, err := os.Lstat(filepath.Join(dir, p.Disk))
	if err != nil || !disk.Mode().IsRegular() || disk.Size() != info.Size() {
		return cause
	}
	// Reset AUX first. Both replacements are atomic, so retrying after
	// interruption either repeats AUX or starts from the intact seed.
	if err := sparsefile.Copy(ctx, windowsVerbatimIfReserved(filepath.Join(dir, "aux.pre-eacs")), windowsVerbatimIfReserved(filepath.Join(dir, p.Aux))); err != nil {
		return fmt.Errorf("restore first-boot AUX: %w", err)
	}
	if err := os.Rename(seed, filepath.Join(dir, p.Disk)); err != nil {
		return fmt.Errorf("restore first-boot disk: %w", err)
	}
	return nil
}
