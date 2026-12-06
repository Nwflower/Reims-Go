//go:build windows

package app

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

var (
	qqShell32        = syscall.NewLazyDLL("shell32.dll")
	qqProcShellExecW = qqShell32.NewProc("ShellExecuteW")
)

func hasQQProtocolHandler() bool {
	type regLoc struct {
		root registry.Key
		path string
	}
	locs := []regLoc{
		{registry.CURRENT_USER, `Software\Classes\tencent\shell\open\command`},
		{registry.CLASSES_ROOT, `tencent\shell\open\command`},
	}
	for _, loc := range locs {
		k, err := registry.OpenKey(loc.root, loc.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		val, _, err := k.GetStringValue("")
		_ = k.Close()
		if err != nil {
			continue
		}
		exe := extractCommandExecutable(val)
		if exe == "" {
			continue
		}
		if expanded, err := registry.ExpandString(exe); err == nil && expanded != "" {
			exe = expanded
		}
		if fi, err := os.Stat(exe); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

func launchQQProtocol(uri string) error {
	trimmed, err := validateQQGroupProtocolURL(uri)
	if err != nil {
		return err
	}
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := syscall.UTF16PtrFromString(trimmed)
	if err != nil {
		return err
	}
	r, _, callErr := qqProcShellExecW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0,
		0,
		1, // SW_SHOWNORMAL
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW tencent protocol failed (code %d): %w", r, callErr)
	}
	return nil
}
