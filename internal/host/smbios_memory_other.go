//go:build !windows

package host

func probeHostMemorySpec() *HostMemorySpec {
	return nil
}
