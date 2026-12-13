//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/executil"
)

// Spawn starts a session as its own process, so that a device stays with the VM
// after the window or the command that gave it closes.
func Spawn(kind string, opts SessionOptions) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := executil.CommandHidden(context.Background(), exe, SessionArgs(kind, opts)...)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("usb: the session did not start: %w", err)
	}
	return cmd.Process.Release()
}
