package cleanlogin

import (
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestOneShotTokenIssueConsumeRevokeBootGenAndTTL(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	store := &OneShotStore{
		DataRoot: t.TempDir(),
		nowFn:    func() time.Time { return now },
	}

	// 1. Default TTL MUST be 10 minutes per frozen v1.5 spec (P2).
	rec, err := store.Issue(0)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if len(rec.TokenID) != 64 {
		t.Fatalf("expected 64-hex token ID, got %q", rec.TokenID)
	}
	if gotTTL := time.Duration(rec.ExpiresAtUnixNano - rec.IssuedAtUnixNano); gotTTL != 10*time.Minute {
		t.Fatalf("default TTL = %s, want 10m", gotTTL)
	}

	// 2. Atomic single-use Consume succeeds once and rejects replay!
	consumed, err := store.Consume(rec.TokenID)
	if err != nil || consumed.TokenID != rec.TokenID {
		t.Fatalf("Consume(valid) = (%+v, %v)", consumed, err)
	}
	if _, err := store.Consume(rec.TokenID); err == nil {
		t.Fatal("replayed Consume must fail")
	}

	// 3. Expired token MUST fail with ErrTokenExpired on Consume!
	recExp, err := store.Issue(30 * time.Second)
	if err != nil {
		t.Fatalf("Issue(30s): %v", err)
	}
	now = now.Add(31 * time.Second)
	if _, err := store.Consume(recExp.TokenID); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("Consume(expired) = %v, want ErrTokenExpired", err)
	}

	// 4. BootGeneration mismatch MUST fail with ErrTokenBootGenMismatch on Consume!
	recBoot, err := store.Issue(5 * time.Minute)
	if err != nil {
		t.Fatalf("Issue(boot): %v", err)
	}
	if recBoot.BootGeneration != 0 {
		tampered := recBoot
		tampered.BootGeneration = recBoot.BootGeneration - 1
		raw, _ := json.Marshal(tampered)
		_ = os.WriteFile(store.Path(), raw, 0o600)
		if _, err := store.Consume(recBoot.TokenID); !errors.Is(err, ErrTokenBootGenMismatch) {
			t.Fatalf("Consume(wrong boot_gen) = %v, want ErrTokenBootGenMismatch", err)
		}
	} else {
		_ = store.Revoke(recBoot.TokenID, true)
	}

	// 5. Revoke rejects wrong tokenID / wrong SID without deleting file, then revokes cleanly.
	recRev, err := store.Issue(5 * time.Minute)
	if err != nil {
		t.Fatalf("Issue(revoke): %v", err)
	}
	if err := store.Revoke("wrong-token-id", false); !errors.Is(err, ErrTokenMismatch) {
		t.Fatalf("wrong tokenID = %v, want ErrTokenMismatch", err)
	}
	tamperedSID := recRev
	tamperedSID.UserSID = "S-1-5-21-0-0-0-99999"
	rawSID, _ := json.Marshal(tamperedSID)
	_ = os.WriteFile(store.Path(), rawSID, 0o600)
	if err := store.Revoke(recRev.TokenID, false); !errors.Is(err, ErrTokenOwnerMismatch) {
		t.Fatalf("wrong SID = %v, want ErrTokenOwnerMismatch", err)
	}
	origRaw, _ := json.Marshal(recRev)
	_ = os.WriteFile(store.Path(), origRaw, 0o600)
	if err := store.Revoke(recRev.TokenID, false); err != nil {
		t.Fatalf("Revoke(valid): %v", err)
	}
	if err := store.Revoke(recRev.TokenID, false); err == nil {
		t.Fatal("missing token file must fail when allowAlreadyRemoved=false")
	}
	if err := store.Revoke(recRev.TokenID, true); err != nil {
		t.Fatalf("idempotent re-revoke failed: %v", err)
	}
}

func TestProbeWin11FSEFiveLayerHonestReport(t *testing.T) {
	rep := ProbeWin11FSE()
	if rep.Status == "" || rep.SafeFallback == "" {
		t.Fatalf("incomplete FSE probe report: %+v", rep)
	}
	// Unpackaged test binary MUST NEVER falsely claim FSEStatusSupported!
	if rep.Status == FSEStatusSupported {
		t.Fatalf("unpackaged binary must NEVER claim FSEStatusSupported: %+v", rep)
	}
	if runtime.GOOS == "windows" && rep.OSBuild < 26100 && rep.Status != FSEStatusUnsupported {
		t.Fatalf("Windows build %d < 26100 must report unsupported, got %+v", rep.OSBuild, rep)
	}
}
