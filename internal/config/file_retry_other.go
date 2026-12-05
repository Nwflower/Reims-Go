//go:build !windows

package config

func retryFileConflict(op func() error) error { return op() }
