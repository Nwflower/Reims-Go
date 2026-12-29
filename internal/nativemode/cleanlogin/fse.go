package cleanlogin

// FSEStatus classifies the 5-layer Windows 11 24H2+ Full Screen Experience probe.
type FSEStatus string

const (
	FSEStatusSupported   FSEStatus = "supported"
	FSEStatusUnsupported FSEStatus = "unsupported"
	FSEStatusUnknown     FSEStatus = "unknown"
)

// FSEProbeReport captures all 5 specification-aligned layers of the Win11 24H2+
// Full Screen Experience probe (docs/specs/native-mode-windows-v1.md §6/FSE).
// Status is FSEStatusSupported ONLY when ALL 5 layers verify true.
type FSEProbeReport struct {
	Status                        FSEStatus `json:"status"`
	Reason                        string    `json:"reason"`
	OSMajor                       uint32    `json:"os_major"`
	OSMinor                       uint32    `json:"os_minor"`
	OSBuild                       uint32    `json:"os_build"`
	Layer1Build26100OK            bool      `json:"layer1_build_26100_ok"`
	Layer2GamingExperienceAPI     bool      `json:"layer2_gaming_experience_api"`
	Layer3HardwareAndUserEnabled  bool      `json:"layer3_hardware_and_user_enabled"`
	Layer4PackageExtensionPresent bool      `json:"layer4_package_extension_present"`
	Layer5CapabilityAuthorized    bool      `json:"layer5_capability_authorized"`
	RegisteredShell               string    `json:"registered_shell,omitempty"`
	MonitorCount                  int       `json:"monitor_count,omitempty"`
	SafeFallback                  string    `json:"safe_fallback"`
}
