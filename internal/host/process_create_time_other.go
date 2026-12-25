//go:build !windows && !linux

package host

func ProcessCreateTime(uint32) (int64, bool) { return 0, false }
