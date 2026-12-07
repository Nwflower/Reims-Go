//go:build windows

package app

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// ensurePascalReadback turns reims-vgpu's read-back presentation on for a VM
// about to start on an NVIDIA Pascal adapter, whose Windows driver loses the
// runtime's device at a window's first swapchain write
// (host.IsPascalGPU, internal/vmstart/readback_compat.go). The switches in
// the VM's vm.toml are the only place reims-ctl reads them from.
//
// What decides is the GPU this VM draws with, as its vm.toml pins it
// (pascalInUse), not the one the client would recommend for a new VM. A VM on
// `vmware-svga`, or one a person turned read-back off for, changes nothing; an
// error is logged and the VM starts as it was.
func (a *App) ensurePascalReadback(vmDir, name string) {
	cfg, err := vmstart.ReadVMCompatConfig(vmDir)
	if err != nil {
		a.emitVMLog(name, "Warning: could not read vm.toml for the NVIDIA Pascal check: "+err.Error())
		return
	}
	if !cfg.UsesReimsVGPU() {
		return
	}
	if !pascalInUse(host.ProbeVulkanGPUs(), cfg) {
		return
	}
	result, err := vmstart.EnsureReadbackCompat(vmDir)
	switch {
	case err != nil:
		a.emitVMLog(name, "Warning: could not set reims-vgpu's read-back presentation for the NVIDIA Pascal GPU: "+err.Error())
	case result.KeptOff:
		a.emitVMLog(name, "NVIDIA Pascal GPU: reims-vgpu loses the device at a window's swapchain write unless it presents by read-back, and this VM turns that off in its vm.toml (REIMS_VGPU_READBACK_PRESENT = \"0\"), so the window may stay empty. Set it to \"1\" to present by read-back.")
	case result.Changed:
		a.emitVMLog(name, "NVIDIA Pascal GPU: this window is presented by read-back (reims-vgpu's REIMS_VGPU_READBACK_PRESENT).")
	}
}

// pascalInUse reports whether the adapter this VM draws with is a Pascal one.
func pascalInUse(gpus []host.GPUInfo, cfg vmstart.VMCompatConfig) bool {
	// A VM pinned by PCI IDs names its GPU outright: "10de:1ba1".
	if vendor, device, ok := splitPCISelect(cfg.GPUSelect); ok {
		return host.IsPascalGPU(host.GPUInfo{
			VendorID: vendor,
			DeviceID: device,
			Name:     cfg.GPUName,
		})
	}
	// Pinned to a driver's manifest: the adapter that manifest reaches.
	if cfg.GPUDriverFile != "" {
		want := filepath.Base(cfg.GPUDriverFile)
		for _, gpu := range gpus {
			if gpu.VulkanICD != "" && strings.EqualFold(filepath.Base(gpu.VulkanICD), want) {
				return host.IsPascalGPU(gpu)
			}
		}
		return false
	}
	if cfg.GPUDeviceID != "" {
		return host.IsPascalGPU(host.GPUInfo{
			DeviceID: hexDeviceID(cfg.GPUDeviceID),
			Name:     cfg.GPUName,
		})
	}
	// `auto`: reims-ctl picks the adapter itself, by rules this heuristic does
	// not repeat. Any Pascal adapter the host has may be the one it picks, so
	// any of them turns the switches on; the cost of a wrong pick is a window
	// presented by read-back, never a stuck one.
	for _, gpu := range gpus {
		if host.IsPascalGPU(gpu) {
			return true
		}
	}
	return false
}

// splitPCISelect splits reims-ctl's `select` value, "10de:1ba1".
func splitPCISelect(selectValue string) (vendor, device string, ok bool) {
	vendor, device, found := strings.Cut(strings.TrimSpace(selectValue), ":")
	if !found {
		return "", "", false
	}
	vendor, device = strings.TrimSpace(vendor), strings.TrimSpace(device)
	if len(vendor) != 4 || len(device) != 4 || !isHex(vendor) || !isHex(device) {
		return "", "", false
	}
	return vendor, device, true
}

// isHex reports whether s is hex digits alone.
func isHex(s string) bool {
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'a' && r <= 'f':
		case r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return s != ""
}

// hexDeviceID turns the `[gpu]` table's `device_id`, a number, into the four
// hex digits host.IsPascalGPU reads; empty where it is not a number.
func hexDeviceID(raw string) string {
	value, err := strconv.ParseUint(strings.TrimSpace(raw), 0, 32)
	if err != nil || value == 0 {
		return ""
	}
	return fmt.Sprintf("%04x", value)
}
