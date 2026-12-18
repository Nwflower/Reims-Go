package host

import (
	"runtime"

	"github.com/Nwflower/reims-go/internal/secretstore"
	"github.com/Nwflower/reims-go/internal/selfupdate"
)

const (
	ProviderApple         = "apple_vz"
	ProviderWHPX          = "whpx"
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
	RawDisk             bool   `json:"raw_disk"`
	Vulkan              bool   `json:"vulkan"`
	WindowsRuntime      bool   `json:"windows_runtime"`
	ProcessorScheduling bool   `json:"processor_scheduling"`
	HostedIPSW          bool   `json:"hosted_ipsw"`
	Tray                bool   `json:"tray"`
	FullscreenHotkey    bool   `json:"fullscreen_hotkey"`
}

func Platform() Capabilities {
	c := platform(runtime.GOOS, runtime.GOARCH)
	c.Credentials = secretstore.Provider
	if c.Update == "automatic" && selfupdate.Supported() != nil {
		c.Update = "unavailable"
	}
	return c
}

func platform(os, arch string) Capabilities {
	c := Capabilities{Provider: "none", Virtualization: Unsupported, Runner: Unsupported, Update: "unavailable", Credentials: Unsupported}
	switch os {
	case "windows":
		c.Provider, c.Virtualization, c.Runner = ProviderWHPX, Probing, Probing
		c.Credentials = "dpapi"
		if arch == "amd64" {
			c.Update = "automatic"
			c.HostedIPSW = true
		}
		c.CPUAffinity, c.PerformanceCores, c.HypervisorBoot, c.Defender = true, true, true, true
		c.RawDisk, c.Vulkan, c.WindowsRuntime = true, true, true
		c.ProcessorScheduling, c.Tray, c.FullscreenHotkey = true, true, true
	case "darwin":
		c.NativeMenu, c.Update, c.Credentials = true, "manual", "keychain"
		if arch == "arm64" {
			c.Provider, c.Virtualization, c.Runner = ProviderApple, Probing, Probing
		}
	}
	return c
}

func Inspect(dataRoot string) Report {
	r := inspectHardware(dataRoot)
	r.SetVirtualization(nil)
	return r
}

func (r *Report) SetVirtualization(status *AppleVirtualizationStatus) {
	c := platform(r.OS, r.Arch)
	if r.OS == runtime.GOOS && r.Arch == runtime.GOARCH {
		c = Platform()
	}
	r.AppleVirtualization = status
	switch c.Provider {
	case ProviderWHPX:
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
	default:
		// On Linux there is no WHPX/Apple provider: the KVM device (probed into
		// r.WHPX by inspectHardware) is the actual virtualization backend used
		// by reims-vgpu/QEMU. Reflect that readiness so the frontend's
		// hostIsReady() check stops reporting "virtualization not ready" while
		// /dev/kvm is perfectly usable. Runner stays unsupported because the
		// Windows-only embedded runtime is not used on this host.
		if r.OS == "linux" {
			c.Virtualization = NotReady
			if r.WHPX == WHPXReady {
				c.Virtualization = Ready
			}
		}
	}
	r.Capabilities = c
}
