//go:build !windows

package host

func (m *TakeoverMonitor) startPlatformHooks(_ func()) (func(), error) {
	return func() {}, nil
}
