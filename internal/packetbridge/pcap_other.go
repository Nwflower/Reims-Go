//go:build !windows

package packetbridge

import "github.com/Nwflower/reims-go/internal/networkmsg"

type capture struct{}

func Available() error                             { return networkmsg.Error("packet_windows_only", nil) }
func openCapture(string, string) (*capture, error) { return nil, Available() }
func (*capture) read() ([]byte, error)             { return nil, Available() }
func (*capture) write([]byte) error                { return Available() }
func (*capture) close()                            {}
func (*capture) reopen() error                     { return Available() }
