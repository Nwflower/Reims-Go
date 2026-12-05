package app

import wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

// emit sends an event to the frontend, which subscribes in frontend/src/wails.ts.
// Without a window it does nothing.
func (a *App) emit(name string, data ...any) {
	if a.ctx != nil {
		wailsRuntime.EventsEmit(a.ctx, name, data...)
	}
}

// emitStateChanged asks the frontend to read the application state again.
func (a *App) emitStateChanged() { a.emit("reims:state-changed", true) }
