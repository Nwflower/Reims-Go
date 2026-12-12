package datamigrate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// BackupRead/BackupWrite include NTFS named streams and sparse extents.
// Ordinary access checks apply; ownership and ACLs inherit from the new folder.
func migrationReader(file *os.File) io.ReadCloser { return winio.NewBackupFileReader(file, false) }
func migrationWriter(file *os.File, _ os.FileInfo) io.WriteCloser {
	return winio.NewBackupFileWriter(file, false)
}

func checkMigrationDestination(stage *os.Root, files []migrationFile) error {
	for _, file := range files {
		attrs := file.info.Sys().(*syscall.Win32FileAttributeData).FileAttributes
		if file.info.Mode().IsRegular() && attrs&windows.FILE_ATTRIBUTE_SPARSE_FILE != 0 {
			// Probe the actual destination, including mounted folders and network shares.
			const name = ".sparse-test"
			probe, err := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
			if err != nil {
				return err
			}
			return errors.Join(markMigrationFileSparse(probe), probe.Close(), stage.Remove(name))
		}
	}
	return nil
}

func markMigrationFileSparse(file *os.File) error {
	var returned uint32
	err := windows.DeviceIoControl(windows.Handle(file.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &returned, nil)
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return fmt.Errorf("%w: %w", ErrSparseUnsupported, err)
	}
	return err
}

func readMigrationMetadata(root *os.Root, file *migrationFile) error {
	attrs := file.info.Sys().(*syscall.Win32FileAttributeData).FileAttributes
	if attrs&windows.FILE_ATTRIBUTE_ENCRYPTED != 0 {
		return fmt.Errorf("cannot preserve file encryption: %s", file.name)
	}
	if !file.info.IsDir() {
		return nil
	}
	dir, err := root.Open(file.name)
	if err != nil {
		return err
	}
	defer dir.Close()
	reader := migrationReader(dir)
	defer reader.Close()
	streams := winio.NewBackupStreamReader(reader)
	for {
		header, err := streams.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Id == winio.BackupAlternateData {
			return fmt.Errorf("cannot migrate directory with named stream: %s", file.name)
		}
	}
}
