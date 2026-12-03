//go:build !windows

package appwindow

import (
	"context"
	"errors"
)

func RunViewer(context.Context, ViewerOptions) error {
	return errors.New("the app-window viewer requires Windows")
}
