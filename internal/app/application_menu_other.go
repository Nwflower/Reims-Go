//go:build !darwin || !cgo

package app

import "errors"

func (a *App) syncApplicationMenu([]applicationMenuGroup) error {
	return errors.New("native application menu is unavailable")
}
