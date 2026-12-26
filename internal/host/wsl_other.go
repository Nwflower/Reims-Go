//go:build !windows

package host

func probeWSLPlatform() *WSLStatus {
	return &WSLStatus{
		State:  Unsupported,
		Ready:  false,
		Detail: "WSL is only supported on Windows",
	}
}
