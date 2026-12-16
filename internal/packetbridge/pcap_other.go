//go:build !windows && !linux

package packetbridge

import (
	"context"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

type capture struct{}

func Available() error                                   { return networkmsg.Error("packet_windows_only", nil) }
func openCapture(string, string, bool) (*capture, error) { return nil, Available() }
func (*capture) wait(context.Context) error              { return Available() }
func (*capture) read() ([]byte, error)                   { return nil, Available() }
func (*capture) write([]byte) error                      { return Available() }
func (*capture) writeHost([]byte) error                  { return Available() }
func (*capture) signalClose()                            {}
func (*capture) close()                                  {}
func (*capture) reopen() error                           { return Available() }
