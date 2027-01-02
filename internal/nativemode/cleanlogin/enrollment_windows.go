//go:build windows

package cleanlogin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	hkcuRunOncePath = `Software\Microsoft\Windows\CurrentVersion\RunOnce`
	ewxLogoff       = 0x00000000
)

var procExitWindowsEx = user32CleanLogin.NewProc("ExitWindowsEx")

// WindowsEnrollmentBackend implements EnrollmentBackend strictly via per-user
// HKCU RunOnce (never Winlogon Shell/Userinit, never AutoAdminLogon plaintext
// credentials) and ExitWindowsEx(EWX_LOGOFF, 0).
type WindowsEnrollmentBackend struct{}

// DefaultEnrollmentBackend returns the Windows per-user HKCU RunOnce backend.
func DefaultEnrollmentBackend() EnrollmentBackend {
	return WindowsEnrollmentBackend{}
}

func (WindowsEnrollmentBackend) RegisterOneShotStartup(entryName, commandLine string) error {
	name := strings.TrimSpace(entryName)
	if name == "" {
		name = DefaultEntryName
	}
	cmd := strings.TrimSpace(commandLine)
	if cmd == "" {
		return ErrInvalidLauncherPath
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, hkcuRunOncePath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open HKCU RunOnce: %w", err)
	}
	defer func() { _ = k.Close() }()
	if err := k.SetStringValue(name, cmd); err != nil {
		return fmt.Errorf("set HKCU RunOnce value %q: %w", name, err)
	}
	return nil
}

func (WindowsEnrollmentBackend) DeleteOneShotStartup(entryName string) error {
	name := strings.TrimSpace(entryName)
	if name == "" {
		name = DefaultEntryName
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, hkcuRunOncePath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open HKCU RunOnce for delete: %w", err)
	}
	defer func() { _ = k.Close() }()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("delete HKCU RunOnce value %q: %w", name, err)
	}
	return nil
}

func (WindowsEnrollmentBackend) TriggerUserSignOut(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r1, _, callErr := procExitWindowsEx.Call(uintptr(ewxLogoff), 0)
	if r1 == 0 {
		return fmt.Errorf("ExitWindowsEx(EWX_LOGOFF): %w", callErr)
	}
	return nil
}
