//go:build !linux

package macosdriver

// linuxGuestDetails is Linux-only: the Linux VM feature exists only in the
// Linux port, so every other host sees plain reims-ctl macOS guests.
func linuxGuestDetails(string) (bool, string, *int) {
	return false, "", nil
}
