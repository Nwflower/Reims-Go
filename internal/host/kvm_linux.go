//go:build linux

package host

import (
	"bufio"
	"errors"
	"os"
	"runtime"
	"strings"
)

// ProbeKVM reports current KVM readiness. Inspect always re-probes so a cached
// host report cannot authorize a later start.
func ProbeKVM() KVMState {
	cpuVirt := cpuHasHardwareVirt()
	_, statErr := os.Stat("/dev/kvm")
	devExists := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) && errors.Is(statErr, os.ErrPermission) {
		return ClassifyKVM(runtime.GOARCH, cpuVirt, true, true, false)
	}
	openOK, permissionDenied := false, false
	if devExists {
		f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err == nil {
			openOK = true
			_ = f.Close()
		} else if errors.Is(err, os.ErrPermission) {
			permissionDenied = true
		}
	}
	return ClassifyKVM(runtime.GOARCH, cpuVirt, devExists, permissionDenied, openOK)
}

func probeHostKVM() KVMState { return ProbeKVM() }

func cpuHasHardwareVirt() bool {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "flags") && !strings.HasPrefix(line, "Features") {
			continue
		}
		_, flags, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		for _, flag := range strings.Fields(flags) {
			if flag == "vmx" || flag == "svm" {
				return true
			}
		}
	}
	return false
}
