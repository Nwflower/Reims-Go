//go:build !windows

package reimsos

import "fmt"

func systemESP() (GPTPartition, error) {
	return GPTPartition{}, ErrEvidenceUnknown
}

func ProbeHost(_ string, _ []DiskChainEntry, _ UEFIPreflightInput) (HostProbe, error) {
	return HostProbe{}, fmt.Errorf("%w: host firmware probing requires Windows", ErrEvidenceUnknown)
}
