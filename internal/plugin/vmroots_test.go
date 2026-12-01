package plugin

import "testing"

func TestValidateManifestVMRootsStayInsideDataRoot(t *testing.T) {
	base := Manifest{
		ID: "vendor.linux", Version: "1.0.0", Name: LocalizedText{EnUS: "Linux"},
		Permissions: []string{"driver:vm"},
	}
	for _, root := range []string{"", "/absolute", "../outside", "data/../../outside", `C:\outside`, `data\vms`, "."} {
		m := base
		m.Contributes.GuestDrivers = []GuestDriverContribution{{ID: "vendor.driver.linux", VMRoots: []string{root}}}
		if err := ValidateManifest(m, "dev", true); err == nil {
			t.Errorf("VM root %q accepted", root)
		}
	}
	m := base
	m.Contributes.GuestDrivers = []GuestDriverContribution{{ID: "vendor.driver.linux", VMRoots: []string{"data/linux/vms"}}}
	if err := ValidateManifest(m, "dev", true); err != nil {
		t.Fatalf("valid VM root rejected: %v", err)
	}
}
