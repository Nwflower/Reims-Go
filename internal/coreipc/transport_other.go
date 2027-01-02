//go:build unix && !linux && !darwin

package coreipc

// Refuse connections where we cannot establish same-user kernel credentials.
func socketCredentials(int) (int, int, error) { return 0, 0, ErrAuth }
