//go:build !windows

package datamigrate

import (
	"bytes"
	"io"
	"os"
)

func migrationReader(file *os.File) io.ReadCloser  { return io.NopCloser(file) }
func migrationWriter(file *os.File) io.WriteCloser { return sparseWriter{file} }

func checkMigrationDestination(*os.Root, []migrationFile) error { return nil }

type sparseWriter struct{ file *os.File }

var zeroBlock [1024 * 1024]byte

func (s sparseWriter) Write(p []byte) (int, error) {
	if bytes.Equal(p, zeroBlock[:len(p)]) {
		_, err := s.file.Seek(int64(len(p)), io.SeekCurrent)
		return len(p), err
	}
	return s.file.Write(p)
}

func (s sparseWriter) Close() error {
	size, err := s.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	return s.file.Truncate(size)
}
