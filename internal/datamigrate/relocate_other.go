//go:build !windows

package datamigrate

import (
	"bytes"
	"io"
	"os"
)

func migrationReader(file *os.File) io.ReadCloser { return io.NopCloser(file) }

type sparseWriter struct {
	file            *os.File
	offset, pending int64
	release         func(*os.File, int64, int64) error
}

var zeroBlock [4096]byte

func (s *sparseWriter) Write(p []byte) (int, error) {
	// Coalesce adjacent data and holes separately. A single written page
	// must not force allocation of the entire 1 MiB transfer buffer.
	start := 0
	for start < len(p) {
		end := start
		var hole bool
		for end < len(p) {
			n := min(len(zeroBlock), len(p)-end)
			zero := bytes.Equal(p[end:end+n], zeroBlock[:n])
			if end != start && zero != hole {
				break
			}
			hole = zero
			end += n
		}
		if hole {
			s.pending += int64(end - start)
		} else {
			if n, err := s.file.WriteAt(p[start:end], s.offset); err != nil {
				return start + n, err
			}
			if err := s.releaseHole(); err != nil {
				return end, err
			}
		}
		s.offset += int64(end - start)
		start = end
	}
	return len(p), nil
}

func (s *sparseWriter) releaseHole() error {
	length := s.pending
	s.pending = 0
	if length == 0 || s.release == nil {
		return nil
	}
	return s.release(s.file, s.offset-length, length)
}

func (s *sparseWriter) Close() error {
	if err := s.file.Truncate(s.offset); err != nil {
		return err
	}
	return s.releaseHole()
}
