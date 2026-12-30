package app

import (
	"context"

	"github.com/Nwflower/reims-go/internal/uihost"
)

func attachUI(a *App, ctx context.Context, host uihost.UIHost) {
	a.ui.Replace(ctx, host, func() {
		// EventsEmit may itself report disconnection while dispatchMu is
		// held. The window is gone, so there is no dismissal to serialize.
		a.confirm.invalidate()
		a.cancelPendingElevations()
	})
}

// Pin replies and watchdog probes to their originating window.
func emitUI(ui *uihost.Session, name string, data ...any) { ui.EventsEmit(name, data...) }
func (a *App) emit(name string, data ...any) {
	if a.shell.core.Events != nil {
		a.shell.core.Events.EventsEmit(a.baseCtx(), name, data...)
		return
	}
	emitUI(a.ui.Current(), name, data...)
}

// emitStateChanged asks the frontend to read the application state again.
func (a *App) emitStateChanged() { a.emitStateChangedScope("all") }
func (a *App) emitStateChangedScope(scope string) {
	a.emit("reims:state-changed", map[string]string{"scope": scope})
}
