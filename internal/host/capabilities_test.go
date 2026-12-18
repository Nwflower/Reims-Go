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

// On Linux the KVM device is the real virtualization backend. A host with a
// usable /dev/kvm must report virtualization ready so the frontend's
// hostIsReady() check does not show "virtualization not ready".
func TestLinuxCapabilitiesFollowKVM(t *testing.T) {
	// Mimics inspectHardware: WHPX carries the /dev/kvm probe result on Linux.
	lin := Report{OS: "linux", Arch: "amd64", WHPX: WHPXReady}
	lin.SetVirtualization(nil)
	if lin.Capabilities.Virtualization != Ready {
		t.Fatalf("expected virtualization ready with usable /dev/kvm, got %+v", lin.Capabilities)
	}
	lin.WHPX = WHPXNoHypervisor
	lin.SetVirtualization(nil)
	if lin.Capabilities.Virtualization != NotReady {
		t.Fatalf("expected virtualization not ready without /dev/kvm, got %+v", lin.Capabilities)
	}
}
