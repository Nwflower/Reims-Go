// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"strconv"
)

// itoa is strconv.Itoa, kept short where it is only for a log line.
func itoa(v int) string { return strconv.Itoa(v) }

// asyncStatus turns one of the device's short requests into a transfer the host
// can start like any other.
func asyncStatus(call func() (usbStatus, error)) *usbIO {
	ch := make(chan usbResult, 1)
	status, err := call()
	if err != nil {
		status = statusIOError
	}
	ch <- usbResult{Status: status}
	close(ch)
	return &usbIO{result: ch}
}

// statusOf maps an error to the transfer outcome that tells the guest about it.
func statusOf(err error) usbStatus {
	if err == nil {
		return statusSuccess
	}
	return statusIOError
}
