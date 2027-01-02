package host

import "strings"

type DiagnosticFinding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Detail   string `json:"detail,omitempty"`
}

// DiagnoseGPULog recognizes known Vulkan compatibility and device-loss failures.
func DiagnoseGPULog(output string) (code, detail string) {
	lost, floor := gpuLogFindings([]string{output})
	if lost != "" {
		return "gpu_device_lost", lost
	}
	if floor != "" {
		return "gpu_vulkan_floor", floor
	}
	return "", ""
}

func gpuLogFindings(logs []string) (lost, floor string) {
	for _, log := range logs {
		for raw := range strings.SplitSeq(log, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.Contains(line, "metal2vulkan-runtime made it with a precision note (metal2vulkan-degrade-") {
				continue
			}
			if strings.Contains(line, "ERROR_DEVICE_LOST") || strings.Contains(line, "was lost at vkQueueSubmit2") || strings.Contains(line, "rt-device-lost-in-flight") {
				if lost == "" {
					lost = line
				}
				continue
			}
			if floor == "" {
				low := strings.ToLower(line)
				if strings.Contains(line, "VK_ERROR_INCOMPATIBLE_DRIVER") || strings.Contains(low, "no vulkan gpu found") || strings.Contains(low, "meets the floor") || strings.Contains(low, "below the floor") || strings.Contains(low, "no physical device") {
					floor = line
				}
			}
		}
	}
	return lost, floor
}

// GuestGraphicsDisabled follows the last status in the current boot. FyRun
// appends the next process to the same log when macOS restarts.
func GuestGraphicsDisabled(log string) bool {
	failed := max(strings.LastIndex(log, "reims-vgpu: guest drivers left:"), strings.LastIndex(log, "reims-vgpu: guest bundle not used:"))
	recovered := max(strings.LastIndex(log, "reims-vgpu: guest bundle used:"), strings.LastIndex(log, "[Reims-Go] FyRun reboot"))
	return failed > recovered
}

// AnalyzeDiagnostics reports known failures and resource thresholds in a fixed order.
func AnalyzeDiagnostics(rep Report, qemuLog, serialLog string, appLogs []string) []DiagnosticFinding {
	findings := []DiagnosticFinding{}
	if GuestGraphicsDisabled(qemuLog) {
		findings = append(findings, DiagnosticFinding{Code: "guest_graphics_disabled", Severity: "warn", Detail: "Graphics acceleration is not enabled. Shut down the VM, update FyRun and start again. If Metal is still unavailable, restart macOS once. 图形加速未启用。请关机，更新 FyRun 后再启动。若仍无 Metal 支持，请再重启一次 macOS。"})
	}
	lost, floor := gpuLogFindings(append([]string{qemuLog, serialLog}, appLogs...))
	if lost != "" {
		findings = append(findings, DiagnosticFinding{Code: "gpu_device_lost", Severity: "error", Detail: RedactText(lost)})
	}
	if floor != "" {
		findings = append(findings, DiagnosticFinding{Code: "gpu_vulkan_floor", Severity: "error", Detail: RedactText(floor)})
	}
	if st := rep.AppleVirtualization; st != nil {
		if !st.Ready && st.State != Probing {
			findings = append(findings, DiagnosticFinding{Code: "nivfold_unavailable", Severity: "error", Detail: RedactText(st.Detail)})
		}
	} else if (rep.OS == "" || rep.Capabilities.Provider == ProviderWHPX) && rep.WHPX != "" && rep.WHPX != WHPXReady && rep.WHPX != WHPXUnsupported {
		findings = append(findings, DiagnosticFinding{Code: "whpx_unavailable", Severity: "error", Detail: string(rep.WHPX)})
	} else if rep.Capabilities.Provider == ProviderKVM && rep.KVM != "" && rep.KVM != KVMReady && rep.KVM != KVMUnsupported && rep.KVM != KVMProbing {
		findings = append(findings, DiagnosticFinding{Code: "kvm_unavailable", Severity: "error", Detail: string(rep.KVM)})
	}
	if rep.TotalRAMGB > 0 && rep.AvailRAMGB > 0 && rep.AvailRAMGB < 6 {
		findings = append(findings, DiagnosticFinding{Code: "low_memory", Severity: "warn"})
	}
	if rep.FreeDiskGB > 0 && rep.FreeDiskGB < 30 {
		findings = append(findings, DiagnosticFinding{Code: "low_disk", Severity: "warn"})
	}
	return findings
}

// IsBenignQEMULogAdvisory reports whether a QEMU stderr/stdout line is a known
// non-fatal advisory containing "failed to " that should not be flagged as a
// boot error by either the VM activity monitor or the auto-install watchdog.
func IsBenignQEMULogAdvisory(line string) bool {
	low := strings.ToLower(line)
	if strings.Contains(low, "failed to enable nested virtualization") &&
		(strings.Contains(low, "going on without it") || strings.Contains(low, "continuing without nested virt")) {
		return true
	}
	// SDL/libdecor on Wayland can fail to load or initialize the GTK decoration
	// plugin and fall back to cairo while the guest window still opens.
	if strings.Contains(low, "libdecor-gtk.so") &&
		(strings.Contains(low, "failed to load plugin") || strings.Contains(low, "failed to init")) {
		return true
	}
	return strings.Contains(low, "libdecor-gtk") && strings.Contains(low, "failed to initialize")
}
