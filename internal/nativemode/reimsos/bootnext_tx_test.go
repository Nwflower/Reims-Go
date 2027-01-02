package reimsos

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
	"unicode/utf16"
)

func testESP() GPTPartition {
	return GPTPartition{GUID: "12345678-1234-5678-9abc-def012345678", Number: 1, Start: 2048, Blocks: 204800}
}

func testHD() []byte {
	p := testESP()
	node := binary.LittleEndian.AppendUint32([]byte{4, 1, 42, 0}, p.Number)
	node = binary.LittleEndian.AppendUint64(node, p.Start)
	node = binary.LittleEndian.AppendUint64(node, p.Blocks)
	return append(node, 0x78, 0x56, 0x34, 0x12, 0x34, 0x12, 0x78, 0x56, 0x9a, 0xbc, 0xde, 0xf0, 0x12, 0x34, 0x56, 0x78, 2, 2)
}

func testLoadOption(desc, path string) []byte {
	return testDeviceOption(desc, path, testHD())
}

func testDeviceOption(desc, path string, prefix []byte) []byte {
	text := func(s string) []byte {
		var raw []byte
		for _, u := range utf16.Encode([]rune(s + "\x00")) {
			raw = binary.LittleEndian.AppendUint16(raw, u)
		}
		return raw
	}
	name := text(path)
	nodes := binary.LittleEndian.AppendUint16(append(prefix, 4, 4), uint16(len(name)+4))
	nodes = append(nodes, name...)
	nodes = append(nodes, 0x7f, 0xff, 4, 0)
	hdr := binary.LittleEndian.AppendUint16([]byte{1, 0, 0, 0}, uint16(len(nodes)))
	return append(append(hdr, text(desc)...), nodes...)
}

type testFirmware struct {
	vars      map[string][]byte
	writes    []string
	deletes   []string
	reboots   int
	onWrite   func(string)
	onReboot  func() error
	deleteErr error
}

func (s *testFirmware) ReadVar(k string) ([]byte, error) {
	v, ok := s.vars[k]
	if !ok {
		return nil, ErrVarNotFound
	}
	return bytes.Clone(v), nil
}
func (s *testFirmware) WriteVar(k string, v []byte) error {
	s.vars[k] = bytes.Clone(v)
	s.writes = append(s.writes, k)
	if s.onWrite != nil {
		s.onWrite(k)
	}
	return nil
}
func (s *testFirmware) DeleteVar(k string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	delete(s.vars, k)
	s.deletes = append(s.deletes, k)
	return nil
}
func (s *testFirmware) Reboot() error {
	s.reboots++
	if s.onReboot != nil {
		return s.onReboot()
	}
	return nil
}

const dataID = "c6fe55dc-79b5-42fc-a281-7db02c1777b5"

func transactionFixture(t *testing.T) (*BootNextTransaction, BootNextRequest, *testFirmware) {
	t.Helper()
	store := &testFirmware{vars: map[string][]byte{
		"BootOrder": {1, 0}, "BootCurrent": {1, 0}, "SecureBoot": {0},
		"Boot0001":                 testLoadOption("Windows", windowsLoader),
		"ReimsOSLastConsumedNonce": binary.LittleEndian.AppendUint64(nil, 40),
	}}
	raw := testLoadOption("ReimsOS", reimsLoader)
	req := BootNextRequest{ExplicitUserConfirmed: true, TargetVolumeGUID: dataID, LoadOption: raw,
		Preflight: UEFIPreflightInput{
			UEFIEnabled: EvidenceTrue, SecureBootEnabled: EvidenceFalse, WindowsDefaultBootOrder: EvidenceTrue,
			HasExistingBootNext: EvidenceFalse, AnyBitLockerActive: EvidenceFalse,
			ShimVersion: "15.8", MokManagerVersion: "15.8", ShimPath: reimsLoader, MokManagerPath: "mmx64.efi",
			Stage2Path: "grubx64.efi", ShimDefaultLoaderName: "grubx64.efi", DeployedStage2Name: "grubx64.efi",
			ExpectedLoadOptionSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)),
		}}
	return &BootNextTransaction{Store: store, Trigger: store, DataRoot: t.TempDir(),
		ResolveESP:    func() (GPTPartition, error) { return testESP(), nil },
		ResolveVolume: func(*os.File) (string, error) { return dataID, nil }}, req, store
}

func TestTransactionRechecksWindowsDefault(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		for name, mutate := range map[string]func(*testFirmware){
			"changed order": func(s *testFirmware) {
				s.vars["Boot0002"] = testLoadOption("Windows Boot Manager", reimsLoader)
				s.vars["BootOrder"] = []byte{2, 0, 1, 0}
			},
			"inactive": func(s *testFirmware) { s.vars["Boot0001"][0] = 0 },
			"missing":  func(s *testFirmware) { delete(s.vars, "Boot0001") },
			"no ESP":   func(s *testFirmware) { s.vars["Boot0001"] = testDeviceOption("Windows", windowsLoader, nil) },
			"wrong ESP": func(s *testFirmware) {
				hd := testHD()
				hd[24]++
				s.vars["Boot0001"] = testDeviceOption("Windows", windowsLoader, hd)
			},
		} {
			t.Run(fmt.Sprintf("reuse=%t/%s", reuse, name), func(t *testing.T) {
				tx, r, s := transactionFixture(t)
				if reuse {
					r.Preflight.HasReimsOSBootEntry = true
					r.Preflight.ReimsOSBootEntryDevicePathMatches = true
					r.Preflight.ReimsOSShimFingerprintMatches = true
					s.vars["Boot0000"] = r.LoadOption
				}
				result, err := EvaluateUEFIPreflight(r.Preflight)
				if err != nil || !result.Allowed || result.NeedsBootEntryRebuild == reuse {
					t.Fatalf("preflight: %+v %v", result, err)
				}
				mutate(s)
				if _, err := tx.Execute(r); !errors.Is(err, ErrDefaultBootNotWindows) {
					t.Fatalf("Execute: %v", err)
				}
				if len(s.writes)+len(s.deletes)+s.reboots != 0 {
					t.Fatalf("side effects: %+v", s)
				}
				if _, err := os.Stat(filepath.Join(tx.DataRoot, "handoff.nonce")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("nonce reserved: %v", err)
				}
			})
		}
	}
}

func TestDefaultChangedAfterEntryCreation(t *testing.T) {
	tx, r, s := transactionFixture(t)
	s.onWrite = func(k string) {
		if k == "Boot0000" {
			s.vars["BootOrder"] = []byte{0, 0}
		}
	}
	if _, err := tx.Execute(r); !errors.Is(err, ErrDefaultBootNotWindows) || !slices.Equal(s.writes, []string{"Boot0000"}) || s.reboots != 0 {
		t.Fatalf("BootNext not gated: %v %v", err, s.writes)
	}
}

func TestRollbackRetryAfterDeleteFailure(t *testing.T) {
	for _, replaced := range []bool{false, true} {
		t.Run(fmt.Sprintf("replaced=%t", replaced), func(t *testing.T) {
			tx, r, s := transactionFixture(t)
			receipt, err := tx.Execute(r)
			if err != nil {
				t.Fatal(err)
			}
			s.deleteErr = os.ErrPermission
			if err := tx.Rollback(receipt); !errors.Is(err, os.ErrPermission) {
				t.Fatal(err)
			}
			if !VerifyRollbackOwnership(receipt, true, 0, sha256.Sum256(r.LoadOption)) {
				t.Fatal("receipt retired on failed delete")
			}
			path := filepath.Join(tx.DataRoot, "handoff.json")
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
			s.deleteErr = nil
			if replaced {
				s.vars["BootNext"] = []byte{1, 0}
				if err := tx.Rollback(receipt); !errors.Is(err, errOwnership) || len(s.deletes) != 0 {
					t.Fatalf("foreign entry: %v", err)
				}
			} else {
				if err := tx.Rollback(receipt); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(s.deletes, []string{"BootNext"}) || s.vars["BootNext"] != nil {
					t.Fatal("retry did not delete BootNext")
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("handoff remains: %v", err)
				}
			}
			if VerifyRollbackOwnership(receipt, true, 0, sha256.Sum256(r.LoadOption)) {
				t.Fatal("receipt still live")
			}
		})
	}
}

func TestTransactionGatesBeforeAnyWrite(t *testing.T) {
	for name, mutate := range map[string]func(*BootNextRequest, *testFirmware){
		"no consent":        func(r *BootNextRequest, _ *testFirmware) { r.ExplicitUserConfirmed = false },
		"invalid preflight": func(r *BootNextRequest, _ *testFirmware) { r.Preflight.SecureBootEnabled = EvidenceUnknown },
		"unpinned":          func(r *BootNextRequest, _ *testFirmware) { r.Preflight.ExpectedLoadOptionSHA256 = "" },
		"wrong volume":      func(r *BootNextRequest, _ *testFirmware) { r.TargetVolumeGUID = "01234567-89ab-cdef-0123-456789abcdef" },
		"occupied":          func(_ *BootNextRequest, s *testFirmware) { s.vars["Boot0000"] = []byte{7} },
		"reserved":          func(_ *BootNextRequest, s *testFirmware) { s.vars["BootOrder"] = []byte{1, 0, 0, 0} },
		"prior BootNext":    func(_ *BootNextRequest, s *testFirmware) { s.vars["BootNext"] = []byte{0, 0} },
		"no counter":        func(_ *BootNextRequest, s *testFirmware) { delete(s.vars, "ReimsOSLastConsumedNonce") },
		"exhausted": func(_ *BootNextRequest, s *testFirmware) {
			s.vars["ReimsOSLastConsumedNonce"] = bytes.Repeat([]byte{255}, 8)
		},
	} {
		t.Run(name, func(t *testing.T) {
			tx, r, s := transactionFixture(t)
			mutate(&r, s)
			if _, err := tx.Execute(r); err == nil || len(s.writes)+len(s.deletes)+s.reboots != 0 {
				t.Fatalf("side effects or missing error: %v %+v", err, s)
			}
		})
	}
}

func TestBootNextConflictsPreserved(t *testing.T) {
	for _, stage := range []string{"Boot0000", "BootNext", "reboot", "same ID changed option"} {
		t.Run(stage, func(t *testing.T) {
			tx, r, s := transactionFixture(t)
			hijack := func() { s.vars["BootNext"] = []byte{9, 0} }
			s.onWrite = func(k string) {
				if k == stage {
					hijack()
				}
			}
			s.onReboot = func() error {
				if stage == "reboot" {
					hijack()
				} else {
					s.vars["Boot0000"] = append(r.LoadOption, 1)
				}
				return errors.New("reboot denied")
			}
			_, err := tx.Execute(r)
			if err == nil || len(s.deletes) > 0 || s.vars["BootNext"] == nil {
				t.Fatalf("unsafe rollback: %v %+v", err, s)
			}
			if stage == "Boot0000" && (!errors.Is(err, ErrThirdPartyBootNextConflict) || len(s.writes) != 1) {
				t.Fatal("pre-write race missed")
			}
			if stage == "BootNext" || stage == "Boot0000" {
				if s.reboots != 0 || s.vars["BootNext"][0] != 9 {
					t.Fatal("conflicting BootNext overwritten or triggered")
				}
			} else if _, err := os.Stat(filepath.Join(tx.DataRoot, "handoff.json")); err != nil {
				t.Fatal("unowned handoff not preserved")
			}
		})
	}
}

func TestBootNextFailedHandoffAndReboot(t *testing.T) {
	for _, stage := range []string{"handoff", "reboot"} {
		t.Run(stage, func(t *testing.T) {
			tx, r, s := transactionFixture(t)
			path := filepath.Join(tx.DataRoot, "handoff.json")
			if stage == "handoff" {
				s.onWrite = func(k string) {
					if k == "BootNext" {
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					}
				}
			} else {
				s.onReboot = func() error { return errors.New("cancelled") }
			}
			receipt, err := tx.Execute(r)
			if err == nil || !slices.Equal(s.deletes, []string{"BootNext"}) || VerifyRollbackOwnership(receipt, true, 0, sha256.Sum256(r.LoadOption)) {
				t.Fatalf("rollback failed: %v %+v", err, s)
			}
			info, err := os.Stat(path)
			if stage == "handoff" && (s.reboots != 0 || err != nil || !info.IsDir()) {
				t.Fatal("unrelated path changed or reboot attempted")
			}
			if stage == "reboot" && (s.reboots != 1 || !os.IsNotExist(err)) {
				t.Fatal("cancelled handoff still present")
			}
		})
	}
}

func TestBootNextReceiptAndMonotonicNonce(t *testing.T) {
	tx, r, s := transactionFixture(t)
	var old BootNextWriteReceipt
	wantWrites := []string{"Boot0000"}
	for i := uint64(41); i <= 42; i++ {
		wantWrites = append(wantWrites, "BootNext")
		receipt, err := tx.Execute(r)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.writes, wantWrites) || !bytes.Equal(s.vars["BootOrder"], []byte{1, 0}) {
			t.Fatal(s.writes)
		}
		raw, err := os.ReadFile(filepath.Join(tx.DataRoot, "handoff.json"))
		var h struct {
			Nonce  uint64
			Volume string `json:"volume_guid"`
			Intent bool   `json:"reboot_intent"`
		}
		if err != nil || json.Unmarshal(raw, &h) != nil || h.Nonce != i || h.Volume != dataID || !h.Intent {
			t.Fatalf("handoff=%s err=%v", raw, err)
		}
		digest := sha256.Sum256(r.LoadOption)
		if !VerifyRollbackOwnership(receipt, true, 0, digest) || VerifyRollbackOwnership(receipt, false, 0, digest) {
			t.Fatal("Boot0000 identity")
		}
		for _, mutate := range []func(*BootNextWriteReceipt){
			func(c *BootNextWriteReceipt) { c.proof = nil },
			func(c *BootNextWriteReceipt) { c.WrittenAt = c.WrittenAt.Add(time.Second) },
			func(c *BootNextWriteReceipt) { c.WrittenBootID++ },
			func(c *BootNextWriteReceipt) { c.PreviousBootNextExisted = true },
			func(c *BootNextWriteReceipt) { c.ReimsOSLoadOptionHash[0]++ },
		} {
			forged := receipt
			mutate(&forged)
			if VerifyRollbackOwnership(forged, true, forged.WrittenBootID, forged.ReimsOSLoadOptionHash) || tx.Rollback(forged) == nil {
				t.Fatal("forged receipt accepted")
			}
		}
		if tx.Rollback(old) == nil {
			t.Fatal("stale receipt accepted")
		}
		if err := tx.Rollback(receipt); err != nil {
			t.Fatal(err)
		}
		old = receipt
		r.Preflight.HasReimsOSBootEntry = true
		r.Preflight.ReimsOSBootEntryDevicePathMatches = true
		r.Preflight.ReimsOSShimFingerprintMatches = true
	}
}

func TestReceiptCannotReviveAfterForeignBootNext(t *testing.T) {
	tx, r, s := transactionFixture(t)
	receipt, err := tx.Execute(r)
	if err != nil {
		t.Fatal(err)
	}
	s.vars["BootNext"] = []byte{5, 0}
	if err := tx.Rollback(receipt); !errors.Is(err, errOwnership) {
		t.Fatal(err)
	}
	s.vars["BootNext"] = []byte{0, 0}
	if err := tx.Rollback(receipt); !errors.Is(err, errOwnership) || len(s.deletes) > 0 {
		t.Fatalf("receipt revived: %v", err)
	}
}

func TestRollbackPreservesDifferentHandoff(t *testing.T) {
	tx, r, s := transactionFixture(t)
	receipt, err := tx.Execute(r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tx.DataRoot, "handoff.json")
	if err := os.WriteFile(path, []byte("other generation"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(receipt); !errors.Is(err, errOwnership) || len(s.deletes) > 0 {
		t.Fatalf("foreign generation affected: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "other generation" {
		t.Fatal("foreign handoff removed")
	}
}

func TestRollbackRetiresReceiptOnDeleteVarNotFound(t *testing.T) {
	tx, r, s := transactionFixture(t)
	receipt, err := tx.Execute(r)
	if err != nil {
		t.Fatal(err)
	}
	s.deleteErr = ErrVarNotFound
	if err := tx.Rollback(receipt); !errors.Is(err, ErrVarNotFound) || !errors.Is(err, errOwnership) {
		t.Fatalf("expected ErrVarNotFound+errOwnership, got %v", err)
	}
	// Even if another BootNext with the same ID and LoadOption later appears, the retired receipt MUST fail closed!
	s.deleteErr = nil
	s.vars["BootNext"] = []byte{0, 0}
	if err := tx.Rollback(receipt); !errors.Is(err, errOwnership) || len(s.deletes) != 0 {
		t.Fatalf("retired receipt revived after DeleteVar ErrVarNotFound: err=%v deletes=%v", err, s.deletes)
	}
}
