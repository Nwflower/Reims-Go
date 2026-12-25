package cli

import "github.com/Nwflower/reims-go/internal/appwindow"

// WindowArgs is the desktop window launch protocol shared between CLI and GUI.
type WindowArgs = appwindow.WindowArgs

// StartResult is the JSON payload written by the desktop window to
// WindowArgs.StartResult.
type StartResult = appwindow.StartResult

// ParseWindowArgs parses desktop window launch flags.
func ParseWindowArgs(args []string) (WindowArgs, bool) {
	return appwindow.ParseWindowArgs(args)
}
