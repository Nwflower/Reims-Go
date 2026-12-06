//go:build !windows && (!darwin || !cgo)

package app

func hasQQProtocolHandler() bool {
	return false
}

func launchQQProtocol(string) error {
	return errQQNotInstalled
}
