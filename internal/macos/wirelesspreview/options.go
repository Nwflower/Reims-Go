// Package wirelesspreview reads the per-VM wireless preview settings.
package wirelesspreview

import "github.com/Nwflower/reims-go/internal/macos/reims"

// Read returns the virtual Wi-Fi switch and the saved Windows BLE opt-in.
func Read(dir string) (wifi, bluetooth bool) {
	vm, err := reims.ReadVMToml(dir)
	if err != nil {
		return false, false
	}
	value, _ := vm.ExtraEnv("REIMS_VGPU_WINDOWS_BLUETOOTH_SCAN")
	return vm.WirelessEnabled(), value == "1"
}
