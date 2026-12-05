//go:build !windows

package startprep

func qmpPlatformEndpointGone(error) bool { return false }
