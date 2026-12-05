//go:build !windows

package packetbridge

func AcquireBridgeStart() (func(), error)  { return func() {}, nil }
func AcquireNpcapInstall() (func(), error) { return func() {}, nil }
