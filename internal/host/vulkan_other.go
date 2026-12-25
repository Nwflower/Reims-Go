//go:build !windows && !linux

package host

// ProbeVulkanGPUs returns no adapters on hosts without a Vulkan probe.
func ProbeVulkanGPUs() []GPUInfo { return nil }
