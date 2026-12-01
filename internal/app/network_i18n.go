package app

import "github.com/Nwflower/reims-go/internal/networkmsg"

func (a *App) localizeNetworkError(err *error) {
	*err = networkmsg.Localize(*err, a.locale())
}
