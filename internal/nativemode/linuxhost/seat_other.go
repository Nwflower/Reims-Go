//go:build !linux

package linuxhost

import (
	"context"
	"errors"
)

var errSeatUnavailable = errors.New("logind seat control requires Linux")

func (SystemSeat) ActiveVT(context.Context) (int, error) { return 0, errSeatUnavailable }
func (SystemSeat) SwitchVT(context.Context, int) error   { return errSeatUnavailable }
func (SystemSeat) VerifyDevices(context.Context) error   { return errSeatUnavailable }
