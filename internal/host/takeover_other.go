//go:build !windows

package host

func (m *TakeoverMonitor) startPlatformHooks() func() {
	return func() {}
}
