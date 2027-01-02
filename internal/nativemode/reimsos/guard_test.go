package reimsos

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskHeaderBounds(t *testing.T) {
	for _, tc := range []struct {
		name            string
		size            int
		version, header uint32
		offset          uint64
		length          uint32
		bad             bool
	}{
		{"minimal v2", 72, 2, 0, 0, 0, false},
		{"minimal v3", 104, 3, 104, 0, 0, false},
		{"short v3", 103, 3, 104, 0, 0, true},
		{"missing length", 104, 3, 0, 0, 0, true},
		{"short length", 104, 3, 96, 0, 0, true},
		{"header exceeds file", 104, 3, 112, 0, 0, true},
		{"no offset", 128, 2, 0, 0, 4, true},
		{"no length", 128, 3, 104, 112, 0, true},
		{"overlap", 128, 3, 120, 112, 8, true},
		{"overflow", 128, 2, 0, ^uint64(0), 2, true},
		{"truncated name", 128, 2, 0, 127, 2, true},
		{"blank", 128, 3, 104, 112, 4, true},
		{"nul", 128, 3, 104, 116, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := make([]byte, 128)
			binary.BigEndian.PutUint32(raw, qcow2Magic)
			binary.BigEndian.PutUint32(raw[4:], tc.version)
			binary.BigEndian.PutUint64(raw[8:], tc.offset)
			binary.BigEndian.PutUint32(raw[16:], tc.length)
			binary.BigEndian.PutUint32(raw[100:], tc.header)
			copy(raw[112:], "    x")
			path := filepath.Join(t.TempDir(), "d.qcow2")
			if err := os.WriteFile(path, raw[:tc.size], 0600); err != nil {
				t.Fatal(err)
			}
			_, has, err := InspectDiskBackingFile(path)
			if has || errors.Is(err, ErrMalformedDiskImage) != tc.bad || (err != nil && !tc.bad) {
				t.Fatalf("backing=%v err=%v", has, err)
			}
		})
	}
}

func TestSameHandleVolumeAndHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "overlay.qcow2")
	writeFakeQCOW2(t, path, "parent", 3)
	var checked *os.File
	_, err := VerifyDiskChainOffSystemDrive([]string{path}, "system", func(f *os.File) (string, error) {
		checked = f
		return "data", f.Close()
	})
	if checked == nil || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("image reopened after volume check: %v", err)
	}
	vol, err := ResolveVolumeGUID(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDiskChainOffSystemDrive([]string{path}, strings.ToUpper(vol), nil); !errors.Is(err, ErrDiskOnSystemDrive) {
		t.Fatalf("handle-based system volume guard: %v", err)
	}
}

func TestVolumePolicyCoverage(t *testing.T) {
	chain := []DiskChainEntry{{VolumeGUID: `\\?\Volume{A}\`}, {VolumeGUID: "b", Depth: 1}}
	plain := VolumePolicyInput{Filesystem: FSNTFS, DataVolumeBitLocker: EvidenceFalse, SystemDriveEncrypted: EvidenceFalse}
	policies := map[string]VolumePolicyInput{"a": plain}
	if err := ValidateMultiVolumePolicies(chain, policies); !errors.Is(err, ErrEvidenceUnknown) {
		t.Fatal(err)
	}
	second := plain
	second.Filesystem = FSExFAT
	policies[" B "] = second
	if err := ValidateMultiVolumePolicies(chain, policies); !errors.Is(err, ErrUnsupportedFilesystem) {
		t.Fatal(err)
	}
	second.Filesystem = FSNTFS
	second.EnforceSingleDataVolume = true
	policies[" B "] = second
	if err := ValidateMultiVolumePolicies(chain, policies); !errors.Is(err, ErrBootIdentityMismatch) {
		t.Fatal(err)
	}
	second.EnforceSingleDataVolume = false
	second.DataVolumeBitLocker = EvidenceTrue
	second.BitLockerProtectors = []BitLockerProtector{ProtectorPassword}
	policies[" B "] = second
	if err := ValidateMultiVolumePolicies(chain, policies); err != nil {
		t.Fatal(err)
	}
	_, r, _ := transactionFixture(t)
	if _, err := EvaluatePreflightBundle(chain, policies, r.Preflight); !errors.Is(err, ErrEvidenceUnknown) {
		t.Fatalf("contradictory BitLocker: %v", err)
	}
	r.Preflight.AnyBitLockerActive = EvidenceTrue
	if _, err := EvaluatePreflightBundle(chain, policies, r.Preflight); !errors.Is(err, ErrBitLockerAckRequired) {
		t.Fatal(err)
	}
	r.Preflight.BitLockerRecoveryKeyAck = true
	if _, err := EvaluatePreflightBundle(chain, policies, r.Preflight); err != nil {
		t.Fatal(err)
	}
	policies["A"] = plain
	if err := ValidateMultiVolumePolicies(chain, policies); err == nil {
		t.Fatal("ambiguous aliases")
	}
}

func TestEFIDevicePathOnly(t *testing.T) {
	raw := testLoadOption("启动项 🚀", strings.ToUpper(windowsLoader))
	opt, err := ParseEFILoadOption(append(raw, 1, 2, 3))
	if err != nil || !opt.boots(windowsLoader) || opt.Description != "启动项 🚀" || int(opt.FilePathListLength) != len(opt.FilePathList) {
		t.Fatalf("option: %+v err=%v", opt, err)
	}
	for i := 0; i < len(raw); i++ {
		if _, err := ParseEFILoadOption(raw[:i]); err == nil {
			t.Fatalf("truncation accepted at %d", i)
		}
	}
	fake := testLoadOption(windowsLoader, windowsLoader+".bak")
	opt, err = ParseEFILoadOption(append(fake, raw...))
	if err != nil || opt.boots(windowsLoader) {
		t.Fatal("matched description, suffix or OptionalData")
	}
	raw[0] = 0
	opt, err = ParseEFILoadOption(raw)
	if err != nil || opt.boots(windowsLoader) {
		t.Fatal("inactive option")
	}
	raw[len(raw)-3] = 1
	if _, err := ParseEFILoadOption(raw); err == nil {
		t.Fatal("multiple device paths accepted")
	}
}

func TestFirmwareReadsDoNotInheritSnapshotSafety(t *testing.T) {
	_, req, store := transactionFixture(t)
	req.Preflight.HasReimsOSBootEntry = true
	req.Preflight.ReimsOSShimFingerprintMatches = true
	req.Preflight.SecureBootEnabled = EvidenceTrue
	req.Preflight.SignatureChainVerified = EvidenceTrue
	req.Preflight.ThirdPartyUEFICATrusted = EvidenceTrue
	store.vars["SecureBoot"] = []byte{1}
	store.vars["db"] = signatureList(x509Wire, testCert(t, "microsoft-uefi-2023").Raw)
	store.vars["dbx"] = signatureList(sha256Wire, make([]byte, 32))
	store.vars["Boot0000"] = req.LoadOption
	// Populate independent host observations, so each failing read is
	// the only reason its preflight gate is closed.
	probe := func(read firmwareReader) (HostProbe, error) {
		host := HostProbe{UEFI: req.Preflight}
		err := host.readFirmware(read, req.Preflight, testESP())
		host.UEFI.AnyBitLockerActive = EvidenceFalse
		return host, err
	}
	host, err := probe(store.ReadVar)
	if err != nil {
		t.Fatal(err)
	}
	u := host.UEFI
	if u.WindowsDefaultBootOrder != EvidenceTrue || !u.ReimsOSBootEntryDevicePathMatches || !u.ReimsOSShimFingerprintMatches || u.HasExistingBootNext != EvidenceFalse || host.BootCurrent == nil || *host.BootCurrent != 1 {
		t.Fatalf("firmware: %+v", host)
	}
	if result, err := EvaluateUEFIPreflight(u); err != nil || !result.Allowed {
		t.Fatalf("baseline: %+v %v", result, err)
	}
	for _, tc := range []struct {
		name             string
		readErr, gateErr error
	}{
		{"BootOrder", os.ErrPermission, ErrDefaultBootNotWindows},
		{"BootCurrent", os.ErrPermission, ErrDefaultBootNotWindows},
		{"Boot0001", os.ErrPermission, ErrDefaultBootNotWindows},
		{"BootNext", nil, ErrThirdPartyBootNextConflict},
		{"SecureBoot", nil, ErrEvidenceUnknown},
		{"db", ErrEvidenceUnknown, ErrThirdPartyCAUntrusted},
		{"dbx", ErrEvidenceUnknown, ErrThirdPartyCAUntrusted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := probe(func(k string) ([]byte, error) {
				if k == tc.name {
					return nil, os.ErrPermission
				}
				return store.ReadVar(k)
			})
			if !errors.Is(err, tc.readErr) {
				t.Fatalf("read error: %v, want %v", err, tc.readErr)
			}
			want := u
			switch tc.name {
			case "BootCurrent", "BootOrder", "Boot0001":
				want.WindowsDefaultBootOrder = EvidenceUnknown
				want.HasReimsOSBootEntry = false
				want.ReimsOSBootEntryDevicePathMatches = false
				want.ReimsOSShimFingerprintMatches = false
			case "BootNext":
				want.HasExistingBootNext = EvidenceUnknown
			case "SecureBoot":
				want.SecureBootEnabled = EvidenceUnknown
			case "db", "dbx":
				want.ThirdPartyUEFICATrusted = EvidenceUnknown
			}
			if got.UEFI != want {
				t.Errorf("got %+v, want %+v", got.UEFI, want)
			}
			if tc.name == "BootCurrent" {
				if got.BootCurrent != nil {
					t.Error("BootCurrent inherited")
				}
			} else if got.BootCurrent == nil || *got.BootCurrent != 1 {
				t.Error("lost BootCurrent")
			}
			result, err := EvaluateUEFIPreflight(got.UEFI)
			if result.Allowed || !errors.Is(err, tc.gateErr) {
				t.Fatalf("gate: %+v %v, want %v", result, err, tc.gateErr)
			}
		})
	}
	store.vars["BootNext"] = []byte{0, 0}
	next, err := probe(store.ReadVar)
	if err != nil || next.UEFI.BootNextOwnedByReimsOS != EvidenceUnknown || next.UEFI.HasExistingBootNext != EvidenceTrue || next.UEFI.ExistingBootNextID != 0 {
		t.Fatalf("BootNext ownership inferred: %+v %v", next, err)
	}
	if result, err := EvaluateUEFIPreflight(next.UEFI); result.Allowed || !errors.Is(err, ErrThirdPartyBootNextConflict) {
		t.Fatalf("gate: %+v %v", result, err)
	}
}

func TestMissingHostDatabasesFailEvenWithSecureBootOff(t *testing.T) {
	_, req, s := transactionFixture(t)
	req.Preflight.ThirdPartyUEFICATrusted = EvidenceTrue
	host := HostProbe{UEFI: req.Preflight}
	err := host.readFirmware(s.ReadVar, req.Preflight, testESP())
	if !errors.Is(err, ErrEvidenceUnknown) {
		t.Fatalf("missing firmware databases: %v", err)
	}
	if host.UEFI.ThirdPartyUEFICATrusted != EvidenceUnknown {
		t.Fatalf("inherited snapshot trust: %q", host.UEFI.ThirdPartyUEFICATrusted)
	}
	if host.UEFI.SecureBootEnabled != EvidenceFalse {
		t.Fatalf("lost Secure Boot state: %q", host.UEFI.SecureBootEnabled)
	}
}

func TestWindowsDefaultRequiresSystemESP(t *testing.T) {
	_, req, s := transactionFixture(t)
	s.vars["db"] = signatureList(x509Wire, testCert(t, "microsoft-uefi-2023").Raw)
	s.vars["dbx"] = signatureList(sha256Wire, make([]byte, 32))
	changed := func(offset int) []byte { hd := testHD(); hd[offset]++; return hd }
	full := []byte{2, 1, 12, 0, 0xd0, 0x41, 8, 0x0a, 0, 0, 0, 0, 1, 1, 6, 0, 0, 3, 3, 0x17, 16, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	for _, tc := range []struct {
		name     string
		nodes    []byte
		esp      GPTPartition
		want     EvidenceState
		parseErr error
	}{
		{"short HD", testHD(), testESP(), EvidenceTrue, nil},
		{"full path", append(full, testHD()...), testESP(), EvidenceTrue, nil},
		{"unknown host ESP", testHD(), GPTPartition{}, EvidenceUnknown, nil},
		{"no HD", nil, testESP(), EvidenceFalse, nil},
		{"unknown prefix", append([]byte{0x42, 1, 4, 0}, testHD()...), testESP(), EvidenceFalse, nil},
		{"forged PCI node", append([]byte{1, 1, 4, 0}, testHD()...), testESP(), EvidenceFalse, nil},
		{"partition number", changed(4), testESP(), EvidenceFalse, nil},
		{"start", changed(8), testESP(), EvidenceFalse, nil},
		{"blocks", changed(16), testESP(), EvidenceFalse, nil},
		{"wrong GUID", changed(24), testESP(), EvidenceFalse, nil},
		{"not GPT", changed(40), testESP(), EvidenceFalse, nil},
		{"wrong signature type", changed(41), testESP(), EvidenceFalse, nil},
		{"short HD node", []byte{4, 1, 4, 0}, testESP(), EvidenceUnknown, errLoadOption},
		{"double HD", append(testHD(), testHD()...), testESP(), EvidenceUnknown, errLoadOption},
		{"node after HD", append(testHD(), 1, 1, 6, 0, 0, 0), testESP(), EvidenceUnknown, errLoadOption},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.vars["Boot0001"] = testDeviceOption("Windows", windowsLoader, tc.nodes)
			host := HostProbe{UEFI: req.Preflight}
			err := host.readFirmware(s.ReadVar, req.Preflight, tc.esp)
			if !errors.Is(err, tc.parseErr) {
				t.Fatalf("probe: %v", err)
			}
			if host.UEFI.WindowsDefaultBootOrder != tc.want {
				t.Fatalf("got %q, want %q", host.UEFI.WindowsDefaultBootOrder, tc.want)
			}
			host.UEFI.AnyBitLockerActive = EvidenceFalse
			result, err := EvaluateUEFIPreflight(host.UEFI)
			if tc.want == EvidenceTrue {
				if err != nil || !result.Allowed {
					t.Fatalf("valid ESP rejected: %v", err)
				}
			} else if !errors.Is(err, ErrDefaultBootNotWindows) || result.Allowed {
				t.Fatalf("gate: %+v %v", result, err)
			}
		})
	}
}
