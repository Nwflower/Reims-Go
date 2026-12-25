//go:build !windows

package cli

import "errors"

// Off Windows `vm start` always runs in the command itself. Unix control
// sockets let the CLI talk to a running desktop, but window handoff still
// needs the platform single-instance protocol, which is Windows-only here.
const windowHandoffWorks = false

func findWindow() uintptr { return 0 }

func ForwardVMClose(string) bool { return false }

func WindowForUpdate() uint32 { return 0 }

func DesktopWindowPID() uint32 { return 0 }

func sendToWindow(uintptr, []string, uint32) error { return errors.ErrUnsupported }

func spawnWindow([]string) error { return errors.ErrUnsupported }

func spawnDetachedCLI([]string) error { return errors.ErrUnsupported }
