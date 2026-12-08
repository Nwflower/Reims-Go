//go:build !darwin && !windows

package datamigrate

import "os"

func checkMigrationMetadata(*os.Root, migrationFile) error { return nil }
