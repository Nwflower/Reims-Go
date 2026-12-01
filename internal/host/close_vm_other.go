//go:build !windows

package host

import (
	"context"
	"errors"

	"github.com/Nwflower/reims-go/internal/i18n"
)

type VMCloseChoice uint8

const (
	VMCloseCancel VMCloseChoice = iota
	VMCloseShutdown
	VMCloseSuspend
)

func ConfirmVMClose(context.Context, uintptr, string, i18n.Locale, string, bool) (VMCloseChoice, error) {
	return VMCloseCancel, errors.ErrUnsupported
}
