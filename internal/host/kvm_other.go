//go:build !linux

package host

// ProbeKVM reports KVM as unsupported off Linux hosts.
func ProbeKVM() KVMState { return KVMUnsupported }

func probeHostKVM() KVMState { return KVMUnsupported }
