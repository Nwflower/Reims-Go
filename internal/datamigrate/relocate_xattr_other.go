//go:build !darwin

package datamigrate

import "os"

func syncMigrationXattrs(*os.Root, migrationFile, bool) error { return nil }
