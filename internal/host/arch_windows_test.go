package host

import (
	"debug/pe"
	"testing"
)

func TestWindowsHostArch(t *testing.T) {
	for _, tc := range []struct {
		machine uint16
		want    string
	}{
		{pe.IMAGE_FILE_MACHINE_ARM64, "arm64"},
		{pe.IMAGE_FILE_MACHINE_AMD64, "amd64"},
		{pe.IMAGE_FILE_MACHINE_UNKNOWN, "amd64"},
	} {
		if got := windowsHostArch(tc.machine, "amd64"); got != tc.want {
			t.Errorf("machine %#x: got %q, want %q", tc.machine, got, tc.want)
		}
	}
}
