//go:build !windows

package host

// GuardDialogFocus is only needed by the Windows WebView2 host.
func GuardDialogFocus() error { return nil }
