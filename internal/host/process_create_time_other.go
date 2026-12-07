//go:build !windows

package host

func ProcessCreateTime(uint32) (int64, bool) { return 0, false }
