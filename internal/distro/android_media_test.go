package distro

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAndroidMediaRequiresISOPrimaryVolumeDescriptor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "android.iso")
	image := make([]byte, 0x8048)
	copy(image[0x8000:], "\x01CD001")
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{"primary", image, true},
		{"truncated", image[:0x8006], false},
		{"wrong descriptor", make([]byte, len(image)), false},
		{"extension only", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			report, err := (AndroidMediaInspector{}).Inspect(path)
			if err != nil || report.Supported != tc.want {
				t.Fatalf("Inspect() = %+v, %v", report, err)
			}
		})
	}
}
