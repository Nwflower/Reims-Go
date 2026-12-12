package host

import "testing"

func TestHostCapabilities(t *testing.T) {
	win := Report{OS: "windows", Arch: "amd64", WHPX: WHPXMissing}
	win.SetVirtualization(nil)
	c := win.Capabilities
	if c.Provider != ProviderWHPX || c.Virtualization != NotReady || !c.CPUAffinity || !c.PerformanceCores || !c.HypervisorBoot || !c.Defender || !c.WindowsRuntime || !c.RawDisk || !c.Vulkan || c.Update != "automatic" || c.Credentials != "dpapi" {
		t.Fatal(c)
	}
	win.WHPX = WHPXReady
	win.SetVirtualization(nil)
	if win.Capabilities.Virtualization != Ready {
		t.Fatal(win.Capabilities)
	}
	mac := Report{OS: "darwin", Arch: "arm64", WHPX: WHPXUnsupported}
	mac.SetVirtualization(nil)
	c = mac.Capabilities
	if c.Provider != ProviderApple || c.Virtualization != Probing || !c.NativeMenu || c.CPUAffinity || c.PerformanceCores || c.HypervisorBoot || c.Defender || c.RawDisk || c.WindowsRuntime || c.Update != "manual" {
		t.Fatal(c)
	}
	for _, state := range []string{NotReady, Failed, AuthorizationRequired, Ready} {
		mac.SetVirtualization(&AppleVirtualizationStatus{State: state, Ready: state == Ready})
		if mac.Capabilities.Virtualization != state || mac.Capabilities.Runner != state {
			t.Fatal(mac.Capabilities)
		}
		got := AnalyzeDiagnostics(mac, "", "", nil)
		if state == Ready && len(got) != 0 || state != Ready && (len(got) != 1 || got[0].Code != "nivfold_unavailable") {
			t.Fatal(got)
		}
	}
	for _, c := range []Capabilities{platform("darwin", "amd64"), platform("linux", "arm64")} {
		if c.Virtualization != Unsupported || c.Runner != Unsupported || c.HypervisorBoot {
			t.Fatal(c)
		}
	}
}
