// Package uihost defines the desktop services used by the application.
package uihost

import "context"

type SecondInstanceEvent struct {
	Args             []string `json:"args"`
	WorkingDirectory string   `json:"working_directory"`
}

type FileFilter struct {
	DisplayName string `json:"display_name"`
	Pattern     string `json:"pattern"`
}

type OpenDialogOptions struct {
	Title   string       `json:"title"`
	Filters []FileFilter `json:"filters,omitempty"`
}

type SaveDialogOptions struct {
	Title                string       `json:"title"`
	Filters              []FileFilter `json:"filters,omitempty"`
	DefaultFilename      string       `json:"default_filename,omitempty"`
	CanCreateDirectories bool         `json:"can_create_directories,omitempty"`
}

func Filters(pattern string) []FileFilter {
	if pattern == "" {
		return nil
	}
	return []FileFilter{{DisplayName: pattern, Pattern: pattern}}
}

// UIHost is scoped to one desktop connection. Window and event operations
// dispatch without waiting for user input. Implementations should stop pending
// requests when ctx is canceled. An empty dialog result means user cancellation.
type UIHost interface {
	WindowHide(context.Context)
	WindowShow(context.Context)
	WindowUnminimise(context.Context)
	WindowIsMinimised(context.Context) bool
	WindowReloadApp(context.Context)
	Quit(context.Context)
	OpenFileDialog(context.Context, OpenDialogOptions) (string, error)
	OpenDirectoryDialog(context.Context, OpenDialogOptions) (string, error)
	SaveFileDialog(context.Context, SaveDialogOptions) (string, error)
	ClipboardGetText(context.Context) (string, error)
	ClipboardSetText(context.Context, string) error
	BrowserOpenURL(context.Context, string)
	EventsEmit(context.Context, string, ...any)
	EventsOn(context.Context, string, func(...any)) func()
}
