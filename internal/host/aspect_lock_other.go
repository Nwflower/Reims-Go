//go:build !windows

package host

type aspectLockHook struct{}

func startAspectLockHook(*AspectLockService) *aspectLockHook { return nil }
func (*aspectLockHook) active() bool                         { return false }
func (*aspectLockHook) Close()                               {}
