//go:build windows

package host

import "unsafe"

var procGetSystemFirmwareTable = kernel32.NewProc("GetSystemFirmwareTable")

// firmwareTableProviderRSMB is the Win32 'RSMB' (Raw SMBIOS) table signature.
const firmwareTableProviderRSMB = 0x52534D42

// probeHostMemorySpec reads the host's raw SMBIOS firmware table via
// GetSystemFirmwareTable('RSMB') without administrator privileges and extracts
// the populated physical memory speed and generation.
func probeHostMemorySpec() *HostMemorySpec {
	if err := procGetSystemFirmwareTable.Find(); err != nil {
		return nil
	}
	size, _, _ := procGetSystemFirmwareTable.Call(
		uintptr(firmwareTableProviderRSMB),
		0,
		0,
		0,
	)
	if size < 8 || size > 4*1024*1024 {
		return nil
	}
	buf := make([]byte, size)
	written, _, _ := procGetSystemFirmwareTable.Call(
		uintptr(firmwareTableProviderRSMB),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		size,
	)
	if written < 8 || written > size {
		return nil
	}
	return ParseWindowsRawSMBIOS(buf[:written])
}
