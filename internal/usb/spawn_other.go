//go:build !windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"errors"
)

// ErrUnsupported is what the platform without the device tree answers.
var ErrUnsupported = errors.New("usb: giving a device to a VM needs Windows")

// Spawn starts a session; only Windows can give a device to a VM.
func Spawn(kind string, opts SessionOptions) error { return ErrUnsupported }

// RepairElevated has nothing to repair where devices are never given.
func RepairElevated(ctx context.Context) error { return ErrUnsupported }

// SessionMain runs a session; only Windows gives a device to a VM.
func SessionMain(args []string) int { return 1 }

// HelperMain runs the helper; only Windows needs one.
func HelperMain(args []string) int { return 1 }
