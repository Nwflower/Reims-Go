//go:build !darwin

package datamigrate

import "os"

func syncMigrationXattrs(*os.Root, migrationFile, bool) error { return nil }
func syncFileXattrs(*os.File, map[string]string, bool) error  { return nil }
