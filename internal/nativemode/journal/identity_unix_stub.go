//go:build !windows && !linux && !darwin

package journal

import "fmt"

func ProcessUID(uint32) (int, error) {
	return -1, fmt.Errorf("process UID inspection is unsupported on this platform")
}

func BootGeneration() int64 { return 0 }

func NormalizedImagePath(uint32) (string, error) {
	return "", fmt.Errorf("process image inspection is unsupported on this platform")
}

func processStart(uint32) (int64, error) {
	return 0, fmt.Errorf("process start time inspection is unsupported on this platform")
}

func FindProcessesSinceBatch([]string, int64, uint32, string) (map[string][]ProcessIdentity, map[string]error, error) {
	return nil, nil, fmt.Errorf("process enumeration is unsupported on this platform")
}
