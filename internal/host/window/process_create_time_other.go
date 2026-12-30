//go:build !windows && !linux

package window

func ProcessCreateTime(uint32) (int64, bool) { return 0, false }
