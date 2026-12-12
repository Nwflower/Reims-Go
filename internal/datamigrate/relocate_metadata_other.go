//go:build !darwin && !windows

package datamigrate

import (
	"io"
	"os"
)

func readMigrationMetadata(*os.Root, *migrationFile) error { return nil }

func checkMigrationDestination(*os.Root, []migrationFile) error { return nil }

func migrationWriter(file *os.File, _ os.FileInfo) io.WriteCloser { return &sparseWriter{file: file} }
