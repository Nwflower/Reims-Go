//go:build windows

package app

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func TestPascalInUse(t *testing.T) {
	pascal := host.GPUInfo{Name: "NVIDIA GeForce GTX 1070", VendorID: "10de", DeviceID: "1ba1", VulkanICD: `C:\VulkanRT\nv-vk64.json`}
	ampere := host.GPUInfo{Name: "NVIDIA GeForce RTX 3080", VendorID: "10de", DeviceID: "2206", VulkanICD: `C:\VulkanRT\nv-vk64.json`}
	amd := host.GPUInfo{Name: "AMD Radeon RX 580", VendorID: "1002", DeviceID: "67df", VulkanICD: `C:\AMD\amd-vulkan64.json`}

	cases := []struct {
		name string
		gpus []host.GPUInfo
		cfg  vmstart.VMCompatConfig
		want bool
	}{
		{
			name: "a VM pinned to the Pascal card by PCI IDs",
			gpus: []host.GPUInfo{ampere},
			cfg:  vmstart.VMCompatConfig{GPUSelect: "10de:1ba1"},
			want: true,
		},
		{
			name: "a VM pinned to another card by PCI IDs",
			gpus: []host.GPUInfo{pascal},
			cfg:  vmstart.VMCompatConfig{GPUSelect: "10de:2206"},
			want: false,
		},
		{
			name: "a VM pinned to the manifest that reaches the Pascal card",
			gpus: []host.GPUInfo{pascal, amd},
			cfg:  vmstart.VMCompatConfig{GPUDriverFile: `C:\VulkanRT\nv-vk64.json`},
			want: true,
		},
		{
			name: "a VM pinned to the manifest that reaches only the AMD card",
			gpus: []host.GPUInfo{pascal, amd},
			cfg:  vmstart.VMCompatConfig{GPUDriverFile: `C:\AMD\amd-vulkan64.json`},
			want: false,
		},
		{
			name: "a VM pinned by device ID",
			gpus: []host.GPUInfo{},
			cfg:  vmstart.VMCompatConfig{GPUDeviceID: "0x1ba1"},
			want: true,
		},
		{
			name: "on auto, a host with a Pascal card",
			gpus: []host.GPUInfo{ampere, pascal},
			cfg:  vmstart.VMCompatConfig{},
			want: true,
		},
		{
			name: "on auto, a host without one",
			gpus: []host.GPUInfo{ampere, amd},
			cfg:  vmstart.VMCompatConfig{},
			want: false,
		},
		{
			name: "a probe that found no GPU",
			gpus: nil,
			cfg:  vmstart.VMCompatConfig{},
			want: false,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := pascalInUse(c.gpus, c.cfg); got != c.want {
				t.Errorf("pascalInUse = %v, want %v", got, c.want)
			}
		})
	}
}

func TestSplitPCISelect(t *testing.T) {
	if vendor, device, ok := splitPCISelect("10de:1ba1"); !ok || vendor != "10de" || device != "1ba1" {
		t.Errorf(`splitPCISelect("10de:1ba1") = (%q, %q, %v)`, vendor, device, ok)
	}
	for _, bad := range []string{"", "10de", "10de:1ba", "zzzz:1ba1", "10de:1ba1:0"} {
		if _, _, ok := splitPCISelect(bad); ok {
			t.Errorf("splitPCISelect(%q) told a select, want none", bad)
		}
	}
}

func TestHexDeviceID(t *testing.T) {
	if got := hexDeviceID("0x1ba1"); got != "1ba1" {
		t.Errorf(`hexDeviceID("0x1ba1") = %q`, got)
	}
	if got := hexDeviceID("7073"); got != "1ba1" {
		t.Errorf(`hexDeviceID("7073") = %q, want 1ba1`, got)
	}
	for _, bad := range []string{"", "0", "not a number"} {
		if got := hexDeviceID(bad); got != "" {
			t.Errorf("hexDeviceID(%q) = %q, want empty", bad, got)
		}
	}
}
