//go:build darwin && cgo

package main

// Wails' macOS file dialogs use UTType. Link the framework explicitly while
// the pinned Wails version does not include it in its cgo linker flags.

// #cgo LDFLAGS: -framework UniformTypeIdentifiers
import "C"
