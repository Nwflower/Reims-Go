//go:build !darwin && !windows

package datamigrate

import "os"

func readMigrationMetadata(*os.Root, *migrationFile) error { return nil }
