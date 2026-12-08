package datamigrate

import (
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// BackupRead/BackupWrite include NTFS named streams and sparse extents.
// Ordinary access checks apply; ownership and ACLs inherit from the new folder.
func migrationReader(file *os.File) io.ReadCloser  { return winio.NewBackupFileReader(file, false) }
func migrationWriter(file *os.File) io.WriteCloser { return winio.NewBackupFileWriter(file, false) }

func checkMigrationMetadata(root *os.Root, file migrationFile) error {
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
