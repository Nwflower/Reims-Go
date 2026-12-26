package host

import "testing"

func TestWindowsARMHostCannotUseX64WHPX(t *testing.T) {
	// A stale report, even one with a usable GPU and a pending boot change,
	// must not invite another enable/reboot cycle.
	for _, state := range []WHPXState{WHPXMissing, WHPXReady, WHPXUnsupported} {
		win := Report{
			OS: "windows", Arch: "arm64", WHPX: state, PendingHypervisorBoot: HypervisorBootAuto,
			RecommendedGPU: &GPUInfo{Name: "GPU"}, GPUs: []GPUInfo{{Name: "GPU"}},
		}
		win.SetVirtualization(nil)
		c := win.Capabilities
		if c.Provider != ProviderWHPX || c.Virtualization != Unsupported || c.Runner != Unsupported ||
			c.HypervisorBoot || c.HostedIPSW || c.WindowsRuntime || !c.Vulkan || c.Credentials != "dpapi" {
			t.Fatal(c)
		}
		if win.WHPX != WHPXUnsupported || win.PendingHypervisorBoot != "" || win.RecommendedGPU != nil || len(win.GPUs) != 1 {
			t.Fatal(win)
		}
		if got := AnalyzeDiagnostics(win, "", "", nil); len(got) != 0 {
			t.Fatal(got)
		}
	}
}

func TestHostCapabilities(t *testing.T) {
	win := Report{OS: "windows", Arch: "amd64", WHPX: WHPXMissing}
	win.SetVirtualization(nil)
	c := win.Capabilities
	if c.Provider != ProviderWHPX || c.Virtualization != NotReady || !c.CPUAffinity || !c.PerformanceCores || !c.HypervisorBoot || !c.Defender || !c.WindowsRuntime || !c.PortableRuntime || !c.RawDisk || !c.Vulkan || !c.PacketUplink || c.NativeMenu || c.NativeTitleBar || c.Update != "automatic" || c.Credentials != "dpapi" {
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
	if c.Provider != ProviderApple || c.Virtualization != Probing || !c.NativeMenu || !c.NativeTitleBar || c.CPUAffinity || c.PerformanceCores || c.HypervisorBoot || c.Defender || c.RawDisk || c.WindowsRuntime || c.PortableRuntime || c.PacketUplink || c.Update != "manual" || c.Credentials != "keychain" {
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
	linux := Report{OS: "linux", Arch: "amd64", KVM: KVMMissing}
	linux.SetVirtualization(nil)
	c = linux.Capabilities
	if c.Provider != ProviderKVM || c.Virtualization != NotReady || c.Runner != Probing || c.Update != "manual" || c.Credentials != "secret_service" ||
		c.NativeMenu || !c.NativeTitleBar || !c.Vulkan || !c.PortableRuntime || c.WindowsRuntime || c.Tray || c.FullscreenHotkey || c.PacketUplink ||
		c.HypervisorBoot || c.Defender || c.RawDisk || c.CPUAffinity || c.PerformanceCores || c.ProcessorScheduling || c.HostedIPSW {
		t.Fatal(c)
	}
	linux.KVM = KVMReady
	linux.SetVirtualization(nil)
	if linux.Capabilities.Virtualization != Ready || linux.Capabilities.Runner != Probing {
		t.Fatal(linux.Capabilities)
	}
	for _, state := range []KVMState{KVMMissing, KVMPermission, KVMNoVirt} {
		linux.KVM = state
		linux.SetVirtualization(nil)
		if linux.Capabilities.Virtualization != NotReady || linux.Capabilities.Runner != Probing {
			t.Fatalf("KVM %s: %+v", state, linux.Capabilities)
		}
		got := AnalyzeDiagnostics(linux, "", "", nil)
		if len(got) != 1 || got[0].Code != "kvm_unavailable" || got[0].Detail != string(state) {
			t.Fatalf("KVM %s diagnostics = %+v", state, got)
		}
	}
	for _, c := range []Capabilities{platform("darwin", "amd64"), platform("linux", "arm64")} {
		if c.Virtualization != Unsupported || c.Runner != Unsupported || c.HypervisorBoot || c.Provider == ProviderKVM || c.PortableRuntime {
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
