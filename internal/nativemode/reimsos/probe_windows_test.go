//go:build windows

package reimsos

import "testing"

func TestFirmwareNamespace(t *testing.T) {
	for _, name := range []string{"db", "dbx"} {
		if got := firmwareNamespace(name); got != "{d719b2cb-3d3a-4596-a3bc-dad00e67656f}" {
			t.Fatalf("%s namespace: %s", name, got)
		}
	}
	for _, name := range []string{"BootOrder", "Boot0000", "SecureBoot"} {
		if got := firmwareNamespace(name); got != "{8BE4DF61-93CA-11D2-AA0D-00E098032B8C}" {
			t.Fatalf("%s namespace: %s", name, got)
		}
	}
}

func TestEncryptionEvidence(t *testing.T) {
	off, on, unknown := uint32(0), uint32(1), uint32(2)
	for _, tc := range []struct {
		name                   string
		protection, conversion *uint32
		ok                     bool
	}{
		{"unknown", &unknown, &off, false}, {"missing", nil, &off, false}, {"partial", &off, &unknown, false},
		{"contradiction", &on, &off, false}, {"suspended", &off, &on, true}, {"protected", &on, &on, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := HostProbe{Policies: map[string]VolumePolicyInput{"data": {}}}
			err := p.readEncryption("os", []encryptionStatus{
				{ID: "os", Protection: &off, Conversion: &off},
				{ID: `\\?\Volume{DATA}\`, Protection: tc.protection, Conversion: tc.conversion, Types: []int{3, 8}},
			})
			policy := p.Policies["data"]
			if tc.ok {
				if err != nil || p.UEFI.AnyBitLockerActive != EvidenceTrue || policy.DataVolumeBitLocker != EvidenceTrue || len(policy.BitLockerProtectors) != 2 {
					t.Fatalf("missing encryption: %+v %v", p, err)
				}
			} else if err == nil || p.UEFI.AnyBitLockerActive != EvidenceUnknown || policy.DataVolumeBitLocker != EvidenceUnknown {
				t.Fatalf("unknown treated as safe: %+v %v", p, err)
			}
		})
	}
}
