//go:build !windows

package qmp

// ControlSockets returns candidate QMP socket paths for a VM directory.
func ControlSockets(dir, name, tmp string) []string {
	return []string{SocketPathForVM(dir, name, tmp), SocketPath(dir)}
}
