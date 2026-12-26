//go:build windows

package main

import (
	"github.com/Nwflower/reims-go/internal/app"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

func wailsWindowsOptions(hooks app.Lifecycle) *windows.Options {
	return &windows.Options{
		Theme:                windows.Dark,
		WebviewIsTransparent: false,
		WindowIsTranslucent:  false,
		// Disable WebView2's GPU process: Reims-Go's desktop UI is a lightweight
		// control panel, and software compositing avoids WebView2 GPU process crashes,
		// DXGI surface loss on sleep/resume, and VRAM/TDR contention with reims-vgpu.
		WebviewGpuIsDisabled: true,
		OnSuspend:            hooks.OnSuspend,
		OnResume:             hooks.OnResume,
		CustomTheme: &windows.ThemeSettings{
			DarkModeTitleBar:  windows.RGB(28, 28, 30),
			DarkModeTitleText: windows.RGB(245, 245, 247),
			DarkModeBorder:    windows.RGB(58, 58, 62),
		},
	}
}
