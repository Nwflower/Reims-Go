//go:build !linux

// Package xembed is only implemented on Linux X11 sessions; elsewhere the VM's
// own window cannot be reparented into the app window and the app falls back
// to the frame stream.
package xembed

import "errors"

var errUnsupported = errors.New("xembed: not supported on this platform")

func Available() bool                                { return false }
func FindAppWindow() (uint64, error)                 { return 0, errUnsupported }
func FindVMWindow(int) (uint64, error)               { return 0, errUnsupported }
func Embed(uint64, uint64, int, int, int, int) error { return errUnsupported }
func Move(int, int, int, int) error                  { return errUnsupported }
func Detach() error                                  { return nil }
