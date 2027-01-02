//go:build windows

package cleanlogin

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type rtlOSVersionInfoExW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformId        uint32
	CSDVersion        [128]uint16
	ServicePackMajor  uint16
	ServicePackMinor  uint16
	SuiteMask         uint16
	ProductType       byte
	Reserved          byte
}

var (
	ntdllCleanLogin       = windows.NewLazySystemDLL("ntdll.dll")
	procRtlGetVersion     = ntdllCleanLogin.NewProc("RtlGetVersion")
	kernel32CleanLogin    = windows.NewLazySystemDLL("kernel32.dll")
	procGetCurrentPkgID   = kernel32CleanLogin.NewProc("GetCurrentPackageFullName")
	user32CleanLogin      = syscall.NewLazyDLL("user32.dll")
	procGetSystemMetricsW = user32CleanLogin.NewProc("GetSystemMetrics")
	gamingUICleanLogin    = windows.NewLazySystemDLL("Windows.Gaming.UI.dll")
)

const smCMonitors = 80

func queryExactWindowsVersion() (major, minor, build uint32, ok bool) {
	var info rtlOSVersionInfoExW
	info.OSVersionInfoSize = uint32(unsafe.Sizeof(info))
	r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&info)))
	if r != 0 {
		return 0, 0, 0, false
	}
	return info.MajorVersion, info.MinorVersion, info.BuildNumber, true
}

func probeLayer2GamingExperienceAPI() bool {
	// Verify Windows.Gaming.UI.dll is loadable AND exposes Win11 FSE API entrypoints.
	if err := gamingUICleanLogin.Load(); err != nil {
		return false
	}
	return gamingUICleanLogin.NewProc("DllGetActivationFactory").Find() == nil
}

func probeLayer3HardwareAndUserEnabled() bool {
	// Require BOTH machine hardware/OS capability AND per-user FSE opt-in.
	lm, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\GamingConfiguration`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer lm.Close()
	hw, _, err := lm.GetIntegerValue("FullScreenExperienceSupported")
	if err != nil || hw != 1 {
		return false
	}
	cu, err := registry.OpenKey(registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\GamingConfiguration`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer cu.Close()
	en, _, err := cu.GetIntegerValue("FullScreenExperienceEnabled")
	return err == nil && en == 1
}

func isPackagedMSIXProcess() bool {
	if procGetCurrentPkgID.Find() != nil {
		return false
	}
	var length uint32
	r, _, _ := procGetCurrentPkgID.Call(uintptr(unsafe.Pointer(&length)), 0)
	// ERROR_INSUFFICIENT_BUFFER (122) means process has a package identity;
	// APPMODEL_ERROR_NO_PACKAGE (15700) means unpackaged Win32 binary.
	return r == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) && length > 0
}

func probeRegisteredShell() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon`, registry.QUERY_VALUE)
	if err != nil {
		return "unknown"
	}
	defer k.Close()
	val, _, err := k.GetStringValue("Shell")
	if err != nil || val == "" {
		return "unknown"
	}
	return val
}

// ProbeWin11FSE executes the strict read-only 5-layer Win11 24H2+ Full Screen
// Experience probe. It returns FSEStatusSupported ONLY when ALL 5 layers
// (Build >= 26100, GamingExperience API, hardware+user opt-in, packaged MSIX
// extension, and restricted capability authorization) are verified true.
func ProbeWin11FSE() FSEProbeReport {
	maj, min, build, ok := queryExactWindowsVersion()
	monCount, _, _ := procGetSystemMetricsW.Call(smCMonitors)
	shellName := probeRegisteredShell()
	packaged := isPackagedMSIXProcess()

	rep := FSEProbeReport{
		OSMajor:                       maj,
		OSMinor:                       min,
		OSBuild:                       build,
		Layer1Build26100OK:            ok && maj >= 10 && build >= 26100,
		Layer2GamingExperienceAPI:     probeLayer2GamingExperienceAPI(),
		Layer3HardwareAndUserEnabled:  probeLayer3HardwareAndUserEnabled(),
		Layer4PackageExtensionPresent: false, // unpackaged Win32 never registers MSIX FSE extension
		Layer5CapabilityAuthorized:    false, // restricted gamingFullScreenExperience requires signed MSIX grant
		RegisteredShell:               shellName,
		MonitorCount:                  int(monCount),
		SafeFallback:                  "standard_native_mode",
	}
	if !ok {
		rep.Status = FSEStatusUnknown
		rep.Reason = "RtlGetVersion failed; falling back to standard native mode"
		return rep
	}
	if !rep.Layer1Build26100OK {
		rep.Status = FSEStatusUnsupported
		rep.Reason = fmt.Sprintf("Windows build %d < 26100 (requires Win11 24H2+)", build)
		return rep
	}
	if !rep.Layer2GamingExperienceAPI {
		rep.Status = FSEStatusUnsupported
		rep.Reason = "Windows GamingExperience FSE runtime API unavailable"
		return rep
	}
	if !rep.Layer3HardwareAndUserEnabled {
		rep.Status = FSEStatusUnsupported
		rep.Reason = "Hardware FSE support bit or user-level FSE setting is inactive"
		return rep
	}
	if !packaged || !rep.Layer4PackageExtensionPresent || !rep.Layer5CapabilityAuthorized {
		rep.Status = FSEStatusUnsupported
		rep.Reason = "Current Win32 binary lacks packaged MSIX FSE extension and restricted capability authorization"
		return rep
	}
	rep.Status = FSEStatusSupported
	rep.Reason = "All 5 Win11 24H2+ FSE layers verified"
	return rep
}
