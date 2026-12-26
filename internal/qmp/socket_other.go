//go:build !windows

package qmp

func (SocketLocation) externalSockets() []string { return nil }
