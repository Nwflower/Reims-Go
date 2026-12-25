//go:build !windows

package usbredir

// EnumerateFIDO returns ErrUnsupportedPlatform on non-Windows hosts.
func EnumerateFIDO(_ *USBID) ([]Candidate, error) {
	return nil, ErrUnsupportedPlatform
}

// OpenFIDO returns ErrUnsupportedPlatform on non-Windows hosts.
func OpenFIDO(_ *USBID) (PacketTransport, error) {
	return nil, ErrUnsupportedPlatform
}
