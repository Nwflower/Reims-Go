package host

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func probeDefenderRealtime() bool {
	start, err := defenderDWORD(`SYSTEM\CurrentControlSet\Services\WinDefend`, "Start")
	if err != nil || start == windows.SERVICE_DISABLED {
		return false
	}
	for _, root := range []string{`SOFTWARE\Microsoft\Windows Defender`, `SOFTWARE\Policies\Microsoft\Windows Defender`} {
		disabled, _ := defenderDWORD(root, "DisableAntiSpyware")
		passive, _ := defenderDWORD(root, "PassiveMode")
		realtimeDisabled, _ := defenderDWORD(root+`\Real-Time Protection`, "DisableRealtimeMonitoring")
		if disabled == 1 || passive == 1 || realtimeDisabled == 1 {
			return false
		}
	}
	manager, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return true
	}
	defer windows.CloseServiceHandle(manager)
	service, err := windows.OpenService(manager, windows.StringToUTF16Ptr("WinDefend"), windows.SERVICE_QUERY_STATUS)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return false
		}
		return true
	}
	defer windows.CloseServiceHandle(service)
	var status windows.SERVICE_STATUS
	return windows.QueryServiceStatus(service, &status) != nil || status.CurrentState == windows.SERVICE_RUNNING
}

func defenderDWORD(path, name string) (uint64, error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err != nil {
		return 0, err
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue(name)
	return value, err
}

func OpenWindowsSecurityExclusions() error {
	err := windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr("windowsdefender://threatsettings/"), nil, nil, windows.SW_SHOWNORMAL)
	if err != nil {
		return fmt.Errorf("open Windows Security: %w", err)
	}
	return nil
}
