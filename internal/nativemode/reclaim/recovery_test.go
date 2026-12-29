package reclaim

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

func TestBrokerLostDelayedExit(t *testing.T) {
	for _, phase := range []journal.WALPhase{journal.WALMutating, journal.WALCommitted, journal.WALRestorePending} {
		store := journal.NewStore(t.TempDir())
		path := journal.NormalizePath(filepath.Join(t.TempDir(), "app.exe"))
		j := journal.NewSessionJournal("")
		j.BrokerLost = true
		j.Reclaim = journal.ReclaimSection{Tier: TierARM, Apps: []journal.AppReclaimEntry{{PID: 12, CreateTime100ns: 30, ImagePath: path, Phase: phase}}}
		live, starts := true, 0
		e := TierBExecutor{AuthorizedImages: map[string]string{path: strings.Repeat("a", 64)}, Ops: TierBOps{
			IsAlive:     func(uint32, int64) (bool, error) { return live, nil },
			FindSince:   func(string, int64, uint32, string) ([]journal.ProcessIdentity, error) { return nil, nil },
			LaunchImage: func(string, string) (uint32, error) { starts++; return 333, nil },
		}}
		if err := e.RecoverApps(store, &j, "watchdog"); !errors.Is(err, ErrClosePending) || starts != 0 || j.Reclaim.Apps[0].CloseRequestedAtUnixNano == 0 {
			t.Fatal(phase, j, err)
		}
		live = false
		for range 2 {
			if err := e.RecoverApps(store, &j, "watchdog"); err != nil {
				t.Fatal(err)
			}
		}
		if starts != 1 || j.HasPendingItems() {
			t.Fatal(phase, starts, j)
		}
	}
}

func TestRecoverAppsSkipsOnlyEmptyRecoveryHeader(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	e := TierBExecutor{}
	// Save fills a zero Schema before any filesystem operation, even on failure.
	j := journal.SessionJournal{}
	if err := e.RecoverApps(store, &j, "agent"); err != nil {
		t.Fatal(err)
	}
	if j.Schema != 0 || j.RecoveryStartedAt != 0 || j.RecoveryOwner != "" {
		t.Fatalf("empty recovery began or attempted Save: %+v", j)
	}
	// Block persistence. Even the intent-only shortcut must wait for the header.
	if err := os.WriteFile(store.Dir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	j.Reclaim.Apps = []journal.AppReclaimEntry{{Phase: journal.WALIntentPending}}
	err := e.RecoverApps(store, &j, "watchdog")
	if err == nil || !strings.Contains(err.Error(), "persist recovery header") ||
		j.Reclaim.Apps[0].Phase != journal.WALIntentPending || j.Schema != journal.SchemaVersion {
		t.Fatalf("recovery advanced without persisted header: %+v, %v", j, err)
	}
}

func TestRecoveryClaimsEachInstanceOnceAcrossRetries(t *testing.T) {
	j := journal.NewSessionJournal("multi")
	const image = "editor.exe"
	for range 4 {
		j.Reclaim.Apps = append(j.Reclaim.Apps, journal.AppReclaimEntry{ImagePath: image, Phase: journal.WALCommitted})
	}
	j.Reclaim.Apps[3].Phase = journal.WALRestored
	j.Reclaim.Apps[3].RestoredPID = 1
	launches := 0
	e := TierBExecutor{AuthorizedImages: map[string]string{image: strings.Repeat("b", 64)}, Ops: TierBOps{
		FindSince: func(string, int64, uint32, string) ([]journal.ProcessIdentity, error) {
			matches := []journal.ProcessIdentity{{PID: 1}, {PID: 2}}
			if launches > 0 {
				matches = append(matches, journal.ProcessIdentity{PID: 3})
			}
			return matches, nil
		},
		LaunchImage: func(string, string) (uint32, error) { launches++; return uint32(2 + launches), nil },
	}}
	for _, owner := range []string{"agent", "watchdog"} {
		if err := e.RecoverApps(nil, &j, owner); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []uint32{2, 3, 4, 1} {
		if app := j.Reclaim.Apps[i]; app.RestoredPID != want || app.Phase != journal.WALRestored {
			t.Fatalf("app %d: %+v", i, app)
		}
	}
	if launches != 2 {
		t.Fatalf("launches=%d", launches)
	}
}

func TestUnknownCloseAndDelayedExitStayRecoverable(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	j := journal.NewSessionJournal("delayed")
	unknown := errors.New("identity unavailable")
	const image = "editor.exe"
	e := TierBExecutor{GraceTimeout: time.Minute, AuthorizedImages: map[string]string{image: strings.Repeat("1", 64)}, Ops: TierBOps{
		InspectProcess: func(pid uint32) (LiveProcessInfo, error) {
			return LiveProcessInfo{PID: pid, CreateTime100ns: 42, UserSID: j.UserSID, TSSessionID: j.TSSessionID, ImagePath: image}, nil
		},
		ValidateImage: func(string, string) (string, error) { return image, nil },
		CloseGraceful: func(_ context.Context, _ uint32, _ int64, _ time.Duration, posted func() error) (bool, error) {
			saved, ok, err := store.Load()
			if err != nil || !ok || saved.Reclaim.Apps[0].CloseRequestedAtUnixNano != 0 || saved.Reclaim.Apps[0].Phase != journal.WALMutating {
				t.Fatal("missing pre-close WAL")
			}
			// Simulate slow window enumeration before the final WM_CLOSE.
			time.Sleep(20 * time.Millisecond)
			dispatched := time.Now().UnixNano()
			if err := posted(); err != nil {
				t.Fatal(err)
			}
			saved, ok, err = store.Load()
			if err != nil || !ok || saved.Reclaim.Apps[0].CloseRequestedAtUnixNano < dispatched || saved.Reclaim.Apps[0].Phase != journal.WALMutating {
				t.Fatal("grace window started before delivery")
			}
			return false, unknown
		},
		IsAlive:     func(uint32, int64) (bool, error) { return false, unknown },
		FindSince:   func(string, int64, uint32, string) ([]journal.ProcessIdentity, error) { return nil, nil },
		LaunchImage: func(string, string) (uint32, error) { return 77, nil },
	}}
	if _, err := e.CloseApps(t.Context(), store, &j, []TargetApp{{PID: 5}}, nil); !errors.Is(err, unknown) {
		t.Fatal(err)
	}
	if j.Reclaim.Apps[0].Phase != journal.WALIntentPending {
		t.Fatal("unknown pre-close identity advanced the WAL")
	}
	e.Ops.IsAlive = func(uint32, int64) (bool, error) { return true, nil }
	if _, err := e.CloseApps(t.Context(), store, &j, []TargetApp{{PID: 5}}, nil); !errors.Is(err, unknown) {
		t.Fatal(err)
	}
	e.Ops.IsAlive = func(uint32, int64) (bool, error) { return false, unknown }
	if err := e.RecoverApps(store, &j, "watchdog"); !errors.Is(err, unknown) {
		t.Fatal(err)
	}
	alive := true
	e.Ops.IsAlive = func(uint32, int64) (bool, error) { return alive, nil }
	if err := e.RecoverApps(store, &j, "watchdog"); !errors.Is(err, ErrClosePending) || !j.HasPendingItems() {
		t.Fatal(err)
	}
	// Interrupted after dispatch but before the timestamp was durable.
	j.Reclaim.Apps[0].CloseRequestedAtUnixNano = 0
	if err := e.RecoverApps(store, &j, "watchdog"); !errors.Is(err, ErrClosePending) {
		t.Fatal(err)
	}
	saved, ok, err := store.Load()
	if err != nil || !ok || saved.Reclaim.Apps[0].CloseRequestedAtUnixNano == 0 {
		t.Fatal("recovery grace not saved")
	}
	j = *saved
	start := saved.Reclaim.Apps[0].CloseRequestedAtUnixNano
	if err := e.RecoverApps(store, &j, "startup"); !errors.Is(err, ErrClosePending) || j.Reclaim.Apps[0].CloseRequestedAtUnixNano != start {
		t.Fatal("retry reset the grace period")
	}
	alive = false
	if err := e.RecoverApps(store, &j, "watchdog"); err != nil || j.Reclaim.Apps[0].RestoredPID != 77 {
		t.Fatalf("delayed exit lost: %v %+v", err, j.Reclaim)
	}
	alive = true
	j.Reclaim.Apps[0] = journal.AppReclaimEntry{PID: 5, Phase: journal.WALMutating, CloseRequestedAtUnixNano: time.Now().Add(-time.Hour).UnixNano()}
	if err := e.RecoverApps(store, &j, "watchdog"); err != nil || j.HasPendingItems() || j.Reclaim.Apps[0].RestoredPID != 0 {
		t.Fatal("live app duplicated")
	}
}

func TestWailsExceptionIsNarrow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reims-go.exe")
	if err := os.WriteFile(path, []byte("not executable"), 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := HashFileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	if !IsDenylistedImage(path) {
		t.Fatal("ordinary Wails protection lost")
	}
	if _, err := validateAuthorizedImagePath(path, digest); err == nil {
		t.Fatal("ordinary relaunch allowed")
	}
	if _, err := validateExecutable(path, digest, true); err != nil {
		t.Fatal(err)
	}
	for _, w := range []WailsLauncher{{path, ""}, {path, strings.Repeat("z", 64)}, {path, strings.Repeat("0", 64)}, {"reims-go.exe", digest}, {path + ".cmd", digest}, {filepath.Join(filepath.Dir(path), "explorer.exe"), digest}} {
		if err := w.RelaunchWails(t.Context()); err == nil {
			t.Fatal("untrusted Wails launch accepted")
		}
	}
}
