//go:build !windows

package app

// ensurePascalReadback does nothing off Windows: reims-vgpu presents a window
// through the host's own window system there, without the Pascal driver's
// swapchain path (internal/app/pascal_compat_windows.go).
func (a *App) ensurePascalReadback(string, string) {}
