package host

// WSLStatus describes the read-only host availability of Windows Subsystem for
// Linux as a host facility (D6). Probing never installs, starts, or modifies
// any WSL distribution.
type WSLStatus struct {
	State   string `json:"state,omitempty"` // ready | not_ready | unsupported | failed | probing | authorization_required
	Ready   bool   `json:"ready"`
	ExePath string `json:"exe_path,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// ProbeWSL inspects host WSL availability in read-only mode using platform
// build constraints. It never mutates WSL state or installs components.
func ProbeWSL() *WSLStatus {
	return probeWSLPlatform()
}
