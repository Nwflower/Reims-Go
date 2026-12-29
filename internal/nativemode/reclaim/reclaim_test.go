package reclaim

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

func TestDenylistAndRMFourSafetyGatesAndExactBatch(t *testing.T) {
	for _, critical := range []string{
		`C:\Windows\System32\csrss.exe`,
		`C:\Windows\explorer.exe`,
		`C:\Program Files\Huorong\Sysdiag\bin\HipsDaemon.exe`,
		`C:\Windows\System32\ctfmon.exe`,
		`C:\Program Files\Reims\reims-vmm.exe`,
		`C:\Program Files\Reims\reims-native-agent.exe`,
		`/usr/bin/reims-vmm.exe`,
	} {
		if !IsDenylistedImage(critical) {
			t.Fatalf("expected %q to be denylisted", critical)
		}
	}
	if IsDenylistedImage(`C:\Program Files\Google\Chrome\Application\chrome.exe`) {
		t.Fatal("chrome.exe should NOT be denylisted")
	}

	if !IsRMBlockedError(29) || !IsRMBlockedError(5) || !IsRMBlockedError(353) || IsRMBlockedError(0) {
		t.Fatal("IsRMBlockedError classification mismatch")
	}

	candidates := []RMCandidateInfo{
		{PID: 100, CreateTime100ns: 111, ImagePath: `C:\Apps\chrome.exe`, TSSessionID: 1, Restartable: true, RebootReason: 0, Elevated: false},
		{PID: 101, CreateTime100ns: 222, ImagePath: `C:\Apps\app2.exe`, TSSessionID: 1, Restartable: false, RebootReason: 0, Elevated: false},
		{PID: 102, CreateTime100ns: 333, ImagePath: `C:\Apps\app3.exe`, TSSessionID: 1, Restartable: true, RebootReason: 2, Elevated: false},
		{PID: 103, CreateTime100ns: 444, ImagePath: `C:\Apps\app4.exe`, TSSessionID: 2, Restartable: true, RebootReason: 0, Elevated: false},
		{PID: 104, CreateTime100ns: 555, ImagePath: `C:\Apps\admin.exe`, TSSessionID: 1, Restartable: true, RebootReason: 0, Elevated: true},
		{PID: 105, CreateTime100ns: 666, ImagePath: `C:\Windows\explorer.exe`, TSSessionID: 1, Restartable: true, RebootReason: 0, Elevated: false},
		{PID: 106, CreateTime100ns: 777, ImagePath: `C:\Apps\protected.exe`, TSSessionID: 1, Restartable: true, RebootReason: 0, Elevated: false},
	}
	eligible, skipped := FilterRMCandidates(candidates, 1, map[uint32]bool{106: true})
	if len(eligible) != 1 || eligible[0].PID != 100 {
		t.Fatalf("eligible = %+v, want only PID 100", eligible)
	}
	if len(skipped) != 6 {
		t.Fatalf("skipped len = %d, want 6 (%+v)", len(skipped), skipped)
	}
	// Current TS session 0 (non-interactive Services session) MUST reject all candidates.
	if eligZero, _ := FilterRMCandidates(candidates, 0, nil); len(eligZero) != 0 {
		t.Fatalf("FilterRMCandidates(tsSession=0) returned %+v, want empty", eligZero)
	}

	// VerifyRMExactBatch passes ONLY when the execution session matches exact eligible set.
	if err := VerifyRMExactBatch(eligible, eligible, 1, map[uint32]bool{106: true}); err != nil {
		t.Fatalf("VerifyRMExactBatch(exact): %v", err)
	}
	// Mixed batch containing an extra or ineligible process MUST be rejected!
	mixed := append(append([]RMCandidateInfo(nil), eligible...), candidates[1])
	if err := VerifyRMExactBatch(eligible, mixed, 1, map[uint32]bool{106: true}); !errors.Is(err, ErrRMUnverified) {
		t.Fatalf("VerifyRMExactBatch(mixed) = %v, want ErrRMUnverified", err)
	}
	// PID reuse (different CreateTime100ns) MUST be rejected!
	reused := []RMCandidateInfo{{PID: 100, CreateTime100ns: 999, ImagePath: `C:\Apps\chrome.exe`, TSSessionID: 1, Restartable: true}}
	if err := VerifyRMExactBatch(eligible, reused, 1, nil); !errors.Is(err, ErrRMUnverified) {
		t.Fatalf("VerifyRMExactBatch(reused) = %v, want ErrRMUnverified", err)
	}
}

func TestTierBLiveInspectionAuthorizedManifestAndFailClosedRecovery(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	j := journal.NewSessionJournal("nm-tierb-001")
	j.TSSessionID = 1
	j.UserSID = "S-1-5-21-test"

	chromeNorm := journal.NormalizePath(`C:\Apps\chrome.exe`)
	notepadNorm := journal.NormalizePath(`C:\Apps\notepad.exe`)
	codeNorm := journal.NormalizePath(`C:\Apps\code.exe`)

	liveInfo := map[uint32]LiveProcessInfo{
		2001: {PID: 2001, CreateTime100ns: 100, ImagePath: chromeNorm, TSSessionID: 1, UserSID: j.UserSID, Elevated: false},
		2002: {PID: 2002, CreateTime100ns: 200, ImagePath: notepadNorm, TSSessionID: 1, UserSID: j.UserSID, Elevated: false},
		// Caller spoofs image as chrome.exe, but OS inspection reveals explorer.exe!
		2003: {PID: 2003, CreateTime100ns: 300, ImagePath: `C:\Windows\explorer.exe`, TSSessionID: 1, UserSID: j.UserSID, Elevated: false},
		// Cross-user SID MUST be rejected even if caller passes matching fields!
		2004: {PID: 2004, CreateTime100ns: 400, ImagePath: chromeNorm, TSSessionID: 1, UserSID: "S-1-5-21-other", Elevated: false},
	}

	alive := map[uint32]bool{2001: true, 2002: true}
	var launched []string
	var runningNew []journal.ProcessIdentity
	var scanErr error

	validDigestA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	validDigestB := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	validDigestC := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"

	// Manifest with empty SHA-256 digest MUST be rejected by LoadAuthorizedManifest.
	badManifest := filepath.Join(t.TempDir(), "bad-manifest.json")
	_ = os.WriteFile(badManifest, []byte(`{"images":{"C:\\Apps\\chrome.exe":""}}`), 0o600)
	if _, err := LoadAuthorizedManifest(badManifest); !errors.Is(err, ErrUnauthorizedRelaunch) {
		t.Fatalf("LoadAuthorizedManifest(empty digest) = %v, want ErrUnauthorizedRelaunch", err)
	}

	exec := &TierBExecutor{
		GraceTimeout: 50 * time.Millisecond,
		AuthorizedImages: map[string]string{
			chromeNorm:  validDigestA,
			notepadNorm: validDigestB,
			codeNorm:    validDigestC,
		},
		Ops: TierBOps{
			InspectProcess: func(pid uint32) (LiveProcessInfo, error) {
				if info, ok := liveInfo[pid]; ok {
					return info, nil
				}
				return LiveProcessInfo{}, errors.New("not found")
			},
			ValidateImage: func(imagePath, expectedSHA256 string) (string, error) {
				if !IsValidSHA256Hex(expectedSHA256) {
					return "", ErrUnauthorizedRelaunch
				}
				return imagePath, nil
			},
			CloseGraceful: func(_ context.Context, pid uint32, _ int64, _ time.Duration, posted func() error) (bool, error) {
				if err := posted(); err != nil {
					return false, err
				}
				if pid == 2001 {
					alive[pid] = false
					return true, nil
				}
				return false, nil
			},
			IsAlive: func(pid uint32, _ int64) (bool, error) { return alive[pid], nil },
			FindSince: func(img string, minCT int64, _ uint32, _ string) ([]journal.ProcessIdentity, error) {
				if scanErr != nil {
					return nil, scanErr
				}
				var out []journal.ProcessIdentity
				for _, p := range runningNew {
					if p.CreateTime100ns >= minCT && img == chromeNorm {
						out = append(out, p)
					}
				}
				return out, nil
			},
			LaunchImage: func(imagePath, _ string) (uint32, error) {
				launched = append(launched, imagePath)
				return 9001, nil
			},
			Now100ns: func() int64 { return 500000 },
		},
	}

	skipped, err := exec.CloseApps(context.Background(), store, &j, []TargetApp{
		{PID: 2001, CreateTime100ns: 100, ImagePath: `C:\Apps\chrome.exe`, TSSessionID: 1},
		{PID: 2002, CreateTime100ns: 200, ImagePath: `C:\Apps\notepad.exe`, TSSessionID: 1},
		{PID: 2003, CreateTime100ns: 300, ImagePath: `C:\Apps\chrome.exe`, TSSessionID: 1}, // spoofed!
		{PID: 2004, CreateTime100ns: 400, ImagePath: `C:\Apps\chrome.exe`, TSSessionID: 1}, // wrong SID!
	}, nil)
	if err != nil {
		t.Fatalf("CloseApps: %v", err)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %+v, want 2 (spoofed denylisted + cross_user_sid)", skipped)
	}
	if j.Reclaim.Apps[0].Phase != journal.WALCommitted || j.Reclaim.Apps[1].Phase != journal.WALSkippedUnsaved {
		t.Fatalf("phases = (%s, %s), want (committed, skipped_unsaved)", j.Reclaim.Apps[0].Phase, j.Reclaim.Apps[1].Phase)
	}

	// Dedup scan failure MUST fail closed (NOT relaunch, keep restore_pending).
	_ = j.TransitionAppPhase(0, journal.WALRestorePending)
	j.BeginRecovery("agent", 500000)
	scanErr = errors.New("toolhelp snapshot failed")
	if err := exec.RecoverApps(store, &j, "watchdog"); err == nil {
		t.Fatal("expected RecoverApps to fail closed on dedup scan error")
	}
	if len(launched) != 0 || j.Reclaim.Apps[0].Phase != journal.WALRestorePending {
		t.Fatalf("dedup scan error caused launch=%v or phase=%s", launched, j.Reclaim.Apps[0].Phase)
	}
	saved, ok, err := store.Load()
	if err != nil || !ok || saved.Reclaim.Apps[0].Phase != journal.WALRestorePending {
		t.Fatalf("missing durable restore_pending: %v", err)
	}
	scanErr = os.ErrPermission
	if err := exec.RecoverApps(store, saved, "startup"); !errors.Is(err, os.ErrPermission) || len(launched) != 0 || saved.Reclaim.Apps[0].Phase != journal.WALRestorePending {
		t.Fatalf("unreadable process allowed relaunch: %v", err)
	}
	scanErr = nil

	// Cross-owner deduplication with immutable RecoveryStartedAt.
	runningNew = []journal.ProcessIdentity{{PID: 8888, CreateTime100ns: 500010}}
	exec.Ops.Now100ns = func() int64 { return 999999 }
	if err := exec.RecoverApps(store, &j, "watchdog"); err != nil {
		t.Fatalf("RecoverApps(watchdog): %v", err)
	}
	if j.RecoveryStartedAt != 500000 || len(launched) != 0 || j.Reclaim.Apps[0].RestoredPID != 8888 {
		t.Fatalf("dedup recovery mismatch: start=%d launched=%v app=%+v", j.RecoveryStartedAt, launched, j.Reclaim.Apps[0])
	}

	// Unauthorized image path in journal MUST be rejected and NOT launched.
	jUnauth := journal.NewSessionJournal("nm-unauth")
	jUnauth.Reclaim.Apps = []journal.AppReclaimEntry{
		{PID: 3001, CreateTime100ns: 100, ImagePath: `C:\Evil\payload.exe`, Phase: journal.WALCommitted},
		{PID: 3002, CreateTime100ns: 200, ImagePath: codeNorm, Phase: journal.WALPhase("bogus_phase")},
	}
	if err := exec.RecoverApps(store, &jUnauth, "watchdog"); err == nil {
		t.Fatal("expected error for unauthorized image + unknown WAL phase")
	}
	if len(launched) != 0 {
		t.Fatalf("unauthorized or unknown phase launched %v", launched)
	}
}

func TestCgroupV2ScopeIsolationTraversalAndVerifiedDir(t *testing.T) {
	self := []string{"/user.slice/user-1000.slice/user@1000.service/reims-native.slice/agent.scope"}
	safe, err := VerifyCgroupIsolation(self, []string{
		"/user.slice/user-1000.slice/user@1000.service/app.slice/app-chromium-123.scope",
	})
	if err != nil || len(safe) != 1 {
		t.Fatalf("VerifyCgroupIsolation valid = (%v, %v)", safe, err)
	}

	// Empty target set MUST fail closed.
	if _, err := VerifyCgroupIsolation(self, nil); !errors.Is(err, ErrUnsafeCgroupScope) {
		t.Fatalf("empty target set = %v, want ErrUnsafeCgroupScope", err)
	}

	for _, bad := range []string{
		"/user.slice/user-1000.slice/user@1000.service/app.slice",
		"/user.slice/user-1000.slice/user@1000.service/app.slice/test.scope/..",
		"/user.slice/user-1000.slice/user@1000.service/session.slice/pipewire.service",
		"/user.slice/user-1000.slice/user@1000.service/session.slice/dbus.service",
		"/user.slice/user-1000.slice/user@1000.service/reims-native.slice",
	} {
		if _, err := VerifyCgroupIsolation(self, []string{bad}); !errors.Is(err, ErrUnsafeCgroupScope) {
			t.Fatalf("expected ErrUnsafeCgroupScope for %q, got %v", bad, err)
		}
	}

	cgRoot := t.TempDir()
	scopeRel := "user.slice/user-1000.slice/user@1000.service/app.slice/app-chromium-123.scope"
	cgDir := filepath.Join(cgRoot, filepath.FromSlash(scopeRel))
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	_ = os.WriteFile(filepath.Join(cgDir, "cgroup.freeze"), []byte("0\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cgDir, "cgroup.events"), []byte("populated 1\nfrozen 1\n"), 0o644)

	resolvedDir, err := ResolveVerifiedCgroupDir(cgRoot, self, "/"+scopeRel)
	if err != nil {
		t.Fatalf("ResolveVerifiedCgroupDir: %v", err)
	}
	wasFrozen, err := FreezeCgroupDir(resolvedDir, 200*time.Millisecond)
	if err != nil || wasFrozen {
		t.Fatalf("FreezeCgroupDir = (%v, %v), want (false, nil)", wasFrozen, err)
	}
	if err := ThawCgroupDir(resolvedDir, wasFrozen); err != nil {
		t.Fatalf("ThawCgroupDir: %v", err)
	}
}
