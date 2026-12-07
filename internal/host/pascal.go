package host

import (
	"strconv"
	"strings"
)

// nvidiaVendorID is NVIDIA's PCI vendor ID, as GPUInfo keeps it.
const nvidiaVendorID = "10de"

// IsPascalGPU reports whether g is an NVIDIA Pascal (GP10x) display adapter.
//
// Pascal's Windows driver loses the runtime's device at the first write of a
// window's swapchain image: vkQueueSubmit2 answers ERROR_DEVICE_LOST at
// "blit from the scanout's import into a window's swapchain image", and nothing
// makes that device again, so the window stays empty (Reims-Go #121, #29;
// steelbrain/reims-vgpu#146). reims-vgpu can present those windows by read-back
// instead, which this lets the launcher turn on for a VM
// (internal/vmstart/readback_compat.go).
//
// The device IDs cover GP100 through GP108; a Pascal adapter whose registry
// entry carries no ID is recognised by its name.
func IsPascalGPU(g GPUInfo) bool {
	vendor := strings.ToLower(strings.TrimSpace(g.VendorID))
	if vendor != "" && vendor != nvidiaVendorID {
		return false
	}
	if id, ok := pciDeviceID(g.DeviceID); ok {
		switch {
		case id >= 0x1b00 && id <= 0x1bff: // GP102, GP104 (Titan Xp, 1080 Ti, 1080, 1070)
			return true
		case id >= 0x1c00 && id <= 0x1cff: // GP106, GP107 (1060, 1050, 1050 Ti)
			return true
		case id >= 0x1d00 && id <= 0x1dff: // GP108 (1030)
			return true
		case id >= 0x15f0 && id <= 0x15ff: // GP100 (Tesla P100)
			return true
		}
		return false
	}
	// No device ID to read: a Pascal adapter by its name, where the registry
	// named no vendor either.
	low := strings.ToLower(g.Name)
	return strings.Contains(low, "gtx 10") ||
		strings.Contains(low, "geforce 10") ||
		strings.Contains(low, "pascal") ||
		strings.Contains(low, "p100")
}

// pciDeviceID parses a device ID as GPUInfo keeps it: four hex digits, with or
// without a 0x prefix.
func pciDeviceID(raw string) (uint32, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	if s == "" || len(s) > 4 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}
