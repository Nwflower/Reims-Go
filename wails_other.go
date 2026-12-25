//go:build !windows

package main

import (
	"github.com/Nwflower/reims-go/internal/app"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

func wailsWindowsOptions(app.Lifecycle) *windows.Options { return nil }
