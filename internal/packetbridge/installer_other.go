//go:build !windows

package packetbridge

import "context"

func verifyInstaller(string) error               { return Available() }
func runInstaller(context.Context, string) error { return Available() }
