//go:build !windows

package hostcli

func overlayResponsive() bool { return true }

func enablePerMonitorV2DPI() {}
