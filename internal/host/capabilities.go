package host

import (
	"runtime"

	"github.com/Nwflower/reims-go/internal/secretstore"
	"github.com/Nwflower/reims-go/internal/selfupdate"
)

const (
	ProviderApple         = "apple_vz"
	ProviderWHPX          = "whpx"
	ProviderKVM           = "kvm"
	Unsupported           = "unsupported"
	NotReady              = "not_ready"
	Probing               = "probing"
	Failed                = "failed"
	Ready                 = "ready"
	AuthorizationRequired = "authorization_required"
)

// D6. Capabilities describes system facilities only. Optional VM operations remain
// driver contributions, including those supplied by third parties.
type Capabilities struct {
	Provider            string `json:"provider"`
	Virtualization      string `json:"virtualization"`
	Runner              string `json:"runner"`
	Update              string `json:"update"`
	Credentials         string `json:"credentials"`
	CPUAffinity         bool   `json:"cpu_affinity"`
	PerformanceCores    bool   `json:"performance_cores"`
	HypervisorBoot      bool   `json:"hypervisor_boot"`
	Defender            bool   `json:"defender"`
	NativeMenu          bool   `json:"native_menu"`
	NativeTitleBar      bool   `json:"native_title_bar"`
	RawDisk             bool   `json:"raw_disk"`
	Vulkan              bool   `json:"vulkan"`
	WindowsRuntime      bool   `json:"windows_runtime"`
	PortableRuntime     bool   `json:"portable_runtime"`
	ProcessorScheduling bool   `json:"processor_scheduling"`
	HostedIPSW          bool   `json:"hosted_ipsw"`
	Tray                bool   `json:"tray"`
	FullscreenHotkey    bool   `json:"fullscreen_hotkey"`
	PacketUplink        bool   `json:"packet_uplink"`
}

func Platform() Capabilities {
	c := platform(runtime.GOOS, nativeArch())
	c.Credentials = secretstore.Provider
	// Updates target the running client, even under emulation.
	if runtime.GOOS == "windows" {
		c.Update = "unavailable"
		if selfupdate.Supported() == nil {
			c.Update = "automatic"
		}
	}
	return c
}

func platform(os, arch string) Capabilities {
	c := Capabilities{Provider: "none", Virtualization: Unsupported, Runner: Unsupported, Update: "unavailable", Credentials: Unsupported}
	switch os {
	case "windows":
		c.Provider = ProviderWHPX
		c.Credentials = "dpapi"
		if arch == "amd64" {
			c.Virtualization, c.Runner = Probing, Probing
			c.HypervisorBoot, c.WindowsRuntime, c.PortableRuntime = true, true, true
			c.Update = "automatic"
			c.HostedIPSW = true
		}
		c.CPUAffinity, c.PerformanceCores, c.Defender = true, true, true
		c.RawDisk, c.Vulkan = true, true
		c.ProcessorScheduling, c.Tray, c.FullscreenHotkey = true, true, true
		c.PacketUplink = true
	case "darwin":
		c.NativeMenu, c.NativeTitleBar, c.Update, c.Credentials = true, true, "manual", "keychain"
		if arch == "arm64" {
			c.Provider, c.Virtualization, c.Runner = ProviderApple, Probing, Probing
		}
	case "linux":
		c.NativeTitleBar, c.Update, c.Credentials = true, "manual", "secret_service"
		if arch == "amd64" {
			c.Provider = ProviderKVM
			c.Virtualization, c.Runner = Probing, Probing
			c.Vulkan, c.PortableRuntime = true, true
		}
	}
	return c
}

func Inspect(dataRoot string) Report {
	r := inspectHardware(dataRoot)
	inspectGPUs(&r)
	r.SetVirtualization(nil)
	r.WSL = ProbeWSL()
	return r
}

// InspectStartup is Inspect without the probes that load graphics drivers or
// start other programs, for the first paint of the desktop window.
func InspectStartup(dataRoot string) Report {
	r := inspectHardware(dataRoot)
	r.SetVirtualization(nil)
	r.Probing = true
	return r
}

func (r *Report) SetVirtualization(status *AppleVirtualizationStatus) {
	c := platform(r.OS, r.Arch)
	if r.OS == runtime.GOOS && r.Arch == nativeArch() {
		c = Platform()
	}
	r.AppleVirtualization = status
	switch c.Provider {
	case ProviderWHPX:
		if c.Virtualization == Unsupported {
			r.WHPX, r.WHPXCaps = WHPXUnsupported, WHPXCapabilities{}
			r.PendingHypervisorBoot = ""
			r.RecommendedGPU = nil
			break
		}
		c.Virtualization = NotReady
		if r.WHPX == WHPXReady {
			c.Virtualization = Ready
		}
	case ProviderApple:
		if status != nil {
			c.Runner = status.State
			if status.Ready {
				c.Runner = Ready
			} else if c.Runner == "" {
				c.Runner = Failed
			}
			c.Virtualization = c.Runner
		}
	case ProviderKVM:
		if c.Virtualization == Unsupported {
			r.KVM = KVMUnsupported
			break
		}
		switch r.KVM {
		case KVMReady:
			c.Virtualization = Ready
		case KVMProbing, "":
			c.Virtualization = Probing
		default:
			c.Virtualization = NotReady
		}
	}
	r.Capabilities = c
}
