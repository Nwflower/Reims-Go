package host

// KVMState is the probed Linux KVM readiness shared by doctor, desktop, and CLI.
type KVMState string

const (
	KVMReady       KVMState = "ready"
	KVMMissing     KVMState = "missing"
	KVMPermission  KVMState = "permission"
	KVMNoVirt      KVMState = "no_virt"
	KVMUnsupported KVMState = "unsupported"
	KVMProbing     KVMState = "probing"
)

// ClassifyKVM maps unprivileged Linux probes into a KVM readiness state.
// CPU virtualization disabled is distinct from a missing /dev/kvm node and
// from permission denied on an existing device.
func ClassifyKVM(arch string, cpuVirt, devExists, permissionDenied, openOK bool) KVMState {
	if arch != "amd64" {
		return KVMUnsupported
	}
	if openOK {
		return KVMReady
	}
	if permissionDenied {
		return KVMPermission
	}
	if !cpuVirt {
		return KVMNoVirt
	}
	if !devExists {
		return KVMMissing
	}
	return KVMMissing
}
