//go:build darwin && !cgo

package host

func darwinUsedMemory(_ uint64) (uint64, bool) { return 0, false }
