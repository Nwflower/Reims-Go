// Package wailsadapter connects a UIHost to the in-process desktop runtime.
package wailsadapter

import (
	"context"

	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type WailsAdapter struct{}

func New() uihost.UIHost { return WailsAdapter{} }

func (WailsAdapter) WindowHide(ctx context.Context)       { runtime.WindowHide(ctx) }
func (WailsAdapter) WindowShow(ctx context.Context)       { runtime.WindowShow(ctx) }
func (WailsAdapter) WindowUnminimise(ctx context.Context) { runtime.WindowUnminimise(ctx) }
func (WailsAdapter) WindowIsMinimised(ctx context.Context) bool {
	return runtime.WindowIsMinimised(ctx)
}
func (WailsAdapter) WindowReloadApp(ctx context.Context) { runtime.WindowReloadApp(ctx) }
func (WailsAdapter) Quit(ctx context.Context)            { runtime.Quit(ctx) }

func filters(src []uihost.FileFilter) []runtime.FileFilter {
	var dst []runtime.FileFilter
	for _, f := range src {
		dst = append(dst, runtime.FileFilter(f))
	}
	return dst
}

func (WailsAdapter) OpenFileDialog(ctx context.Context, opts uihost.OpenDialogOptions) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{Title: opts.Title, Filters: filters(opts.Filters)})
}

func (WailsAdapter) OpenDirectoryDialog(ctx context.Context, opts uihost.OpenDialogOptions) (string, error) {
	return runtime.OpenDirectoryDialog(ctx, runtime.OpenDialogOptions{Title: opts.Title, Filters: filters(opts.Filters)})
}

func (WailsAdapter) SaveFileDialog(ctx context.Context, opts uihost.SaveDialogOptions) (string, error) {
	return runtime.SaveFileDialog(ctx, runtime.SaveDialogOptions{
		Title: opts.Title, Filters: filters(opts.Filters),
		DefaultFilename: opts.DefaultFilename, CanCreateDirectories: opts.CanCreateDirectories,
	})
}

func (WailsAdapter) ClipboardGetText(ctx context.Context) (string, error) {
	return runtime.ClipboardGetText(ctx)
}

func (WailsAdapter) ClipboardSetText(ctx context.Context, text string) error {
	return runtime.ClipboardSetText(ctx, text)
}

func (WailsAdapter) BrowserOpenURL(ctx context.Context, url string) {
	runtime.BrowserOpenURL(ctx, url)
}

func (WailsAdapter) EventsEmit(ctx context.Context, name string, data ...any) {
	runtime.EventsEmit(ctx, name, data...)
}

func (WailsAdapter) EventsOn(ctx context.Context, name string, callback func(...any)) func() {
	return runtime.EventsOn(ctx, name, callback)
}
