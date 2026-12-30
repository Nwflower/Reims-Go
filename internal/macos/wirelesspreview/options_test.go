package wirelesspreview

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadWirelessPreview(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		config          string
		wifi, bluetooth bool
	}{
		{"wireless = true\n", true, false},
		{"wireless = true\n[extra_env]\nREIMS_VGPU_WINDOWS_BLUETOOTH_SCAN = '1'\n", true, true},
		{"wireless = true\n[extra_env]\nREIMS_VGPU_WINDOWS_BLUETOOTH_SCAN = '0'\n", true, false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "vm.toml"), []byte(test.config), 0o600); err != nil {
			t.Fatal(err)
		}
		if wifi, bluetooth := Read(dir); wifi != test.wifi || bluetooth != test.bluetooth {
			t.Fatalf("got Wi-Fi=%v Bluetooth=%v, want Wi-Fi=%v Bluetooth=%v", wifi, bluetooth, test.wifi, test.bluetooth)
		}
	}
}
