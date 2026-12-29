package hostcli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/nativemode/reimsos"
)

func TestPhase2MountGuardNonceBaseline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard.json")
	guard := reimsos.MountGuardInput{
		HasBootCurrent: true, HasExpectedBootID: true, HandoffVolumeGUID: "v", TargetVolumeGUID: "v", HandoffNonce: 3,
		SystemDriveEncrypted: reimsos.EvidenceFalse, HiberfilActive: reimsos.EvidenceFalse, NTFSDirty: reimsos.EvidenceFalse, NTFSLogFileClean: reimsos.EvidenceTrue,
	}
	for _, tc := range []struct {
		last  uint64
		known reimsos.EvidenceState
		want  error
	}{
		{0, "", reimsos.ErrEvidenceUnknown}, {0, "true", nil}, {1, "", nil}, {1, "false", reimsos.ErrEvidenceUnknown}, {3, "true", reimsos.ErrHandoffReplay},
	} {
		guard.LastConsumedNonce, guard.LastConsumedNonceKnown = tc.last, tc.known
		raw, err := json.Marshal(guard)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = Run([]string{"reimsos-mount-guard", "--snapshot", path}, &out)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%+v: %v", tc, err)
		}
		if tc.want != nil {
			if out.Len() != 0 {
				t.Fatal("decision leaked on failure")
			}
			continue
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"read_only", "eligible_for_nonce_commit", "phase_c_nonce_commit_required", "rw_upgrade_allowed"} {
			if result[key] != true {
				t.Fatalf("%s absent: %v", key, result)
			}
		}
	}
}

func TestPhase2HostProbeRequiresDisks(t *testing.T) {
	var out bytes.Buffer
	err := Run([]string{"reimsos-preflight", "--probe-host"}, &out)
	if err == nil || err.Error() != "--disks is required (refusing preflight with zero verified VM disks)" || out.Len() != 0 {
		t.Fatalf("missing disk gate: %v %s", err, out.String())
	}
}

func TestSnapshotRollbackComparisonRequiresReceipt(t *testing.T) {
	snap := reimsOSPreflightSnapshot{UEFI: reimsos.UEFIPreflightInput{HasReimsOSBootEntry: true}}
	report := map[string]any{}
	snap.reportRollbackComparison(report)
	if len(report) != 0 {
		t.Fatalf("unexpected comparison: %v", report)
	}
	for _, current := range []uint16{0, 1} {
		report = map[string]any{}
		snap.RollbackCheckCurrent = &current
		snap.reportRollbackComparison(report)
		if report["rollback_identity_valid"] != (current == 0) || report["rollback_authorization_requires_tx_receipt"] != true {
			t.Fatalf("BootNext=%04X: %v", current, report)
		}
	}
}
