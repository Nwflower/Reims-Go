//go:build !windows

package cleanlogin

// ProbeWin11FSE reports unsupported on non-Windows hosts.
func ProbeWin11FSE() FSEProbeReport {
	return FSEProbeReport{
		Status:       FSEStatusUnsupported,
		Reason:       "Win11 Full Screen Experience is Windows-only",
		SafeFallback: "linux_wayland_native_mode",
	}
}
