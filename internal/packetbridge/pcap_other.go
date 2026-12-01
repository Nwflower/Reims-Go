//go:build !windows

package packetbridge

import "fmt"

type capture struct{}

func Available() error                             { return fmt.Errorf("独立出口仅支持 Windows") }
func openCapture(string, string) (*capture, error) { return nil, Available() }
func (*capture) read() ([]byte, error)             { return nil, Available() }
func (*capture) write([]byte) error                { return Available() }
func (*capture) close()                            {}
func (*capture) reopen() error                     { return Available() }
