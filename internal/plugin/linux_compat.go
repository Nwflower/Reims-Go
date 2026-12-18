package plugin

import (
	"runtime"
	"strings"
)

// AccountWord returns the host-appropriate word for the local user account in
// native-executable warnings. Upstream hardcodes "Windows user"; on the Linux
// port that wording is misleading.
func AccountWord() (zh, en string) {
	if runtime.GOOS == "linux" {
		return "宿主", "host"
	}
	return "Windows", "Windows"
}

// LinuxDeclarativeRelax reports whether a plugin package can be safely allowed
// to run on the Linux port despite declaring only a windows-x64 platform.
//
// The upstream Reims-Go market publishes nearly every plugin as windows-x64,
// but many of them are purely declarative packages: locale dictionaries, theme
// assets, settings schemas and rule hooks. Such packages contain no native
// code and run correctly once the platform gate is relaxed. Native Sidecar
// plugins (tier L3/L4, or anything granted process:*) ship a Windows .exe and
// cannot run on Linux, so they keep the strict gate.
//
// This helper is deliberately shared by the market listing check and the
// archive install validation so a plugin that is advertised as compatible can
// actually be installed.
func LinuxDeclarativeRelax(tier Tier, permissions []string) bool {
	if runtime.GOOS != "linux" {
		return false
	}
	switch tier {
	case TierL3, TierL4:
		return false
	}
	for _, p := range permissions {
		if p == "process:spawn" || strings.HasPrefix(p, "process:") {
			return false
		}
	}
	return true
}

// LinuxRelaxedPlatforms returns platforms with a linux-x64 alias added when the
// list declares windows-x64. It is a no-op for other hosts or when no windows
// platform tag is present.
func LinuxRelaxedPlatforms(platforms []string) []string {
	if runtime.GOOS != "linux" {
		return platforms
	}
	hasWindows := false
	hasLinux := false
	for _, p := range platforms {
		l := strings.ToLower(p)
		if l == "windows-x64" || l == "windows/amd64" {
			hasWindows = true
		}
		if strings.HasPrefix(l, "linux") {
			hasLinux = true
		}
	}
	if !hasWindows || hasLinux {
		return platforms
	}
	return append(append([]string(nil), platforms...), "linux-x64")
}
