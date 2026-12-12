//go:build !windows

package reims

func recoverSnapshotNames(string, []DiskSnapshot) error { return nil }
