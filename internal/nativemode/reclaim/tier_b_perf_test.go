package reclaim

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

type batchStats struct{ saves, snapshots, windows, hashes int }

// Use real files, validation and durable WAL writes. No host process is
// signalled or started. Each simulated process exits 150 ms after its post.
func batchFixture(t testing.TB) func() batchStats {
	dir := t.TempDir()
	store := journal.NewStore(dir)
	images := [2]string{}
	auth := map[string]string{}
	for i, name := range []string{"editor.exe", "viewer.exe"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		digest, err := HashFileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		images[i] = journal.NormalizePath(path)
		auth[images[i]] = digest
	}
	targets := make([]TargetApp, 20)
	for i := range targets {
		targets[i].PID = uint32(i + 1)
	}
	return func() batchStats {
		var count batchStats
		j := journal.NewSessionJournal("batch")
		var exits [21]time.Time
		var launches uint32
		e := TierBExecutor{AuthorizedImages: auth, GraceTimeout: time.Second, Ops: TierBOps{
			InspectProcess: func(pid uint32) (LiveProcessInfo, error) {
				return LiveProcessInfo{PID: pid, CreateTime100ns: 42, ImagePath: images[pid%2], UserSID: j.UserSID, TSSessionID: j.TSSessionID}, nil
			},
			save: func(j *journal.SessionJournal) error {
				count.saves++
				return store.Save(j)
			},
			onHash: func() { count.hashes++ },
			collect: func(w windowIndex) error {
				count.windows++
				for pid := range w {
					w[pid] = []uintptr{uintptr(pid)}
				}
				return nil
			},
			post: func(pid uint32, _ int64, w []uintptr) (bool, error) {
				if count.saves != 2 || len(w) != 1 || w[0] != uintptr(pid) {
					t.Fatal("post before WAL or wrong window")
				}
				exits[pid] = time.Now().Add(150 * time.Millisecond)
				return true, nil
			},
			IsAlive: func(pid uint32, _ int64) (bool, error) {
				return exits[pid].IsZero() || time.Now().Before(exits[pid]), nil
			},
			FindBatch: func(paths []string, _ int64, _ uint32, _ string) (map[string][]journal.ProcessIdentity, map[string]error, error) {
				count.snapshots++
				if len(paths) != 2 || count.saves != 5 {
					t.Fatal("unexpected snapshot targets or WAL order")
				}
				return nil, nil, nil
			},
			start: func(string) (uint32, error) { launches++; return 100 + launches, nil },
		}}
		start := time.Now()
		skipped, err := e.CloseApps(t.Context(), store, &j, targets, nil)
		if err != nil || len(skipped) > 0 {
			t.Fatalf("close: %v %v", skipped, err)
		}
		if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
			t.Fatalf("slow close: %v", elapsed)
		}
		wantHashes := 20
		if runtime.GOOS == "windows" {
			wantHashes = 2
		}
		if count.hashes != wantHashes {
			t.Fatalf("close hashes=%d", count.hashes)
		}
		for _, app := range j.Reclaim.Apps {
			if app.Phase != journal.WALCommitted || app.CloseRequestedAtUnixNano == 0 {
				t.Fatalf("close: %+v", app)
			}
		}
		if err := e.RecoverApps(store, &j, "agent"); err != nil {
			t.Fatal(err)
		}
		if launches != 20 || count != (batchStats{6, 1, 1, 2 * wantHashes}) {
			t.Fatalf("launches=%d stats=%+v", launches, count)
		}
		return count
	}
}

func TestTierBBatchBudget(t *testing.T) { batchFixture(t)() }

func BenchmarkTierBCloseAndRecover20Apps(b *testing.B) {
	run := batchFixture(b)
	b.ReportAllocs()
	var stats batchStats
	for b.Loop() {
		stats = run()
	}
	b.ReportMetric(float64(stats.saves), "Save/op")
	b.ReportMetric(float64(stats.snapshots), "snapshots/op")
	b.ReportMetric(float64(stats.windows), "EnumWindows/op")
	b.ReportMetric(float64(stats.hashes), "SHA256/op")
}

func TestImageCacheReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "editor.exe")
	write := func(p, body string) {
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, "old")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	cache := imageCache{onHash: func() { reads++ }}
	defer cache.Close()
	digest, err := HashFileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 10 {
		if _, err := cache.validate(path, digest, false); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS == "windows" {
		if reads != 1 {
			t.Fatalf("reads=%d", reads)
		}
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			f.Close()
			t.Fatal("writer admitted")
		}
		if err := os.Rename(path, path+".old"); err == nil {
			t.Fatal("rename admitted")
		}
		cache.Close()
	} else if reads != 10 {
		t.Fatalf("reads=%d", reads)
	}
	for _, replace := range []bool{false, true} {
		if replace {
			cache.Close()
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
		}
		write(path, "new")
		if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		now, err := os.Stat(path)
		if err != nil || os.SameFile(info, now) == replace || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
			t.Fatalf("identity fixture: %v %v", now, err)
		}
		before := reads
		if _, err := cache.launch(path, digest, func(string) (uint32, error) { t.Fatal("launched modified file"); return 0, nil }); !errors.Is(err, ErrUnauthorizedRelaunch) || reads != before+1 {
			t.Fatalf("replace=%v err=%v reads=%d", replace, err, reads)
		}
	}
}

func TestBatchRecoveryReplaysAfterOutcomeWriteFailure(t *testing.T) {
	store := journal.NewStore(t.TempDir())
	j := journal.NewSessionJournal("batch-retry")
	const path = "editor.exe"
	for range 3 {
		j.Reclaim.Apps = append(j.Reclaim.Apps, journal.AppReclaimEntry{ImagePath: path, Phase: journal.WALCommitted})
	}
	var live []journal.ProcessIdentity
	var scans, writes int
	e := TierBExecutor{AuthorizedImages: map[string]string{path: strings.Repeat("1", 64)}, Ops: TierBOps{
		save: func(j *journal.SessionJournal) error {
			writes++
			if writes == 4 {
				return os.ErrClosed
			}
			return store.Save(j)
		},
		FindBatch: func([]string, int64, uint32, string) (map[string][]journal.ProcessIdentity, map[string]error, error) {
			scans++
			if scans == 1 {
				return nil, nil, os.ErrPermission
			}
			return map[string][]journal.ProcessIdentity{path: live}, nil, nil
		},
		LaunchImage: func(string, string) (uint32, error) {
			pid := uint32(len(live) + 1)
			live = append(live, journal.ProcessIdentity{PID: pid})
			return pid, nil
		},
	}}
	for i, want := range []error{os.ErrPermission, os.ErrClosed} {
		if err := e.RecoverApps(store, &j, "agent"); !errors.Is(err, want) || len(live) != 3*i {
			t.Fatalf("attempt %d: %v live=%v", i, err, live)
		}
		for _, app := range j.Reclaim.Apps {
			if app.Phase != journal.WALRestorePending || app.RestoredPID != 0 {
				t.Fatalf("caller advanced: %+v", app)
			}
		}
		saved, ok, err := store.Load()
		if err != nil || !ok {
			t.Fatal(err)
		}
		j = *saved
		for _, app := range j.Reclaim.Apps {
			if app.Phase != journal.WALRestorePending {
				t.Fatalf("lost pending app: %+v", app)
			}
		}
	}
	if err := e.RecoverApps(store, &j, "watchdog"); err != nil || len(live) != 3 || scans != 3 {
		t.Fatalf("retry: %v live=%v scans=%d", err, live, scans)
	}
	for i, app := range j.Reclaim.Apps {
		if app.Phase != journal.WALRestored || app.RestoredPID != uint32(i+1) {
			t.Fatalf("duplicate claim: %+v", app)
		}
	}
}

func TestProcessRecoveryLowerBound(t *testing.T) {
	pid := uint32(os.Getpid())
	path, err := journal.NormalizedImagePath(pid)
	if err != nil {
		t.Fatal(err)
	}
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok {
		t.Fatal("creation time")
	}
	if runtime.GOOS == "linux" {
		info, err := os.Stat("/proc/self")
		if err != nil || ct != info.ModTime().UnixNano()/100 {
			t.Fatalf("WAL time %d: %v", ct, err)
		}
	}
	for _, delta := range []int64{0, 1, 1000000, 5000000} {
		matches, err := journal.FindProcessesSince(path, ct+delta, journal.CurrentTSSessionID(), journal.CurrentUserSID())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range matches {
			if m.PID == pid {
				found = true
			}
		}
		if found != (delta == 0) {
			t.Fatalf("delta=%d found=%t", delta, found)
		}
	}
}

func TestBatchRecoveryImageIsolationAndInstanceCount(t *testing.T) {
	j := journal.NewSessionJournal("isolated")
	const a, b = "editor.exe", "viewer.exe"
	j.Reclaim.Apps = []journal.AppReclaimEntry{{ImagePath: a, Phase: journal.WALCommitted}}
	for range 10 {
		j.Reclaim.Apps = append(j.Reclaim.Apps, journal.AppReclaimEntry{ImagePath: b, Phase: journal.WALCommitted})
	}
	digest := strings.Repeat("1", 64)
	launches := 0
	e := TierBExecutor{AuthorizedImages: map[string]string{a: digest, b: digest}, Ops: TierBOps{
		FindBatch: func([]string, int64, uint32, string) (map[string][]journal.ProcessIdentity, map[string]error, error) {
			return map[string][]journal.ProcessIdentity{b: {{PID: 1}, {PID: 2}, {PID: 3}}}, map[string]error{a: os.ErrPermission}, nil
		},
		LaunchImage: func(path, _ string) (uint32, error) {
			if path != b {
				t.Fatalf("duplicate launch of %s", path)
			}
			launches++
			return uint32(3 + launches), nil
		},
	}}
	for _, owner := range []string{"agent", "watchdog"} {
		if err := e.RecoverApps(nil, &j, owner); !errors.Is(err, os.ErrPermission) || launches != 7 || j.Reclaim.Apps[0].Phase != journal.WALRestorePending {
			t.Fatalf("err=%v launches=%d apps=%+v", err, launches, j.Reclaim.Apps)
		}
		for i, app := range j.Reclaim.Apps[1:] {
			if app.Phase != journal.WALRestored || app.RestoredPID != uint32(i+1) {
				t.Fatalf("instance %d: %+v", i, app)
			}
		}
	}
}

func TestBatchCloseFaults(t *testing.T) {
	for _, fault := range []string{"crash", "post", "save"} {
		t.Run(fault, func(t *testing.T) {
			store := journal.NewStore(t.TempDir())
			j := journal.NewSessionJournal("fault")
			const image = "editor.exe"
			targets := make([]TargetApp, 10)
			for i := range targets {
				targets[i].PID = uint32(i + 1)
			}
			exited := map[uint32]bool{}
			writes, posts, starts := 0, 0, 0
			e := TierBExecutor{AuthorizedImages: map[string]string{image: strings.Repeat("1", 64)}, Ops: TierBOps{
				InspectProcess: func(pid uint32) (LiveProcessInfo, error) {
					return LiveProcessInfo{PID: pid, CreateTime100ns: 1, ImagePath: image, UserSID: j.UserSID, TSSessionID: j.TSSessionID}, nil
				},
				ValidateImage: func(path, _ string) (string, error) { return path, nil },
				collect:       func(windowIndex) error { return nil },
				IsAlive:       func(pid uint32, _ int64) (bool, error) { return !exited[pid], nil },
				post: func(pid uint32, _ int64, _ []uintptr) (bool, error) {
					posts++
					if fault == "post" && pid == 3 {
						return false, os.ErrPermission
					}
					exited[pid] = true
					if fault == "crash" && posts == 5 {
						panic("crash")
					}
					return true, nil
				},
				save: func(candidate *journal.SessionJournal) error {
					writes++
					if fault == "save" && writes == 4 {
						return os.ErrClosed
					}
					return store.Save(candidate)
				},
				FindSince:   func(string, int64, uint32, string) ([]journal.ProcessIdentity, error) { return nil, nil },
				LaunchImage: func(string, string) (uint32, error) { starts++; return uint32(100 + starts), nil },
			}}
			if fault == "crash" {
				func() {
					defer func() {
						if recover() != "crash" {
							t.Fatal("expected fifth-post crash")
						}
					}()
					_, _ = e.CloseApps(t.Context(), store, &j, targets, nil)
				}()
				saved, ok, err := store.Load()
				if err != nil || !ok || len(saved.Reclaim.Apps) != 10 || posts != 5 {
					t.Fatalf("checkpoint: %v posts=%d", err, posts)
				}
				for _, app := range saved.Reclaim.Apps {
					if app.Phase != journal.WALMutating {
						t.Fatalf("not covered: %+v", app)
					}
				}
				if err := e.RecoverApps(store, saved, "watchdog"); !errors.Is(err, ErrClosePending) || starts != 5 {
					t.Fatalf("restart %v starts=%d", err, starts)
				}
				for i, app := range saved.Reclaim.Apps {
					if i < 5 && (app.Phase != journal.WALRestored || app.RestoredPID == 0) || i >= 5 && (app.Phase != journal.WALMutating || app.CloseRequestedAtUnixNano == 0) {
						t.Fatalf("app %d: %+v", i, app)
					}
				}
				e.GraceTimeout = time.Nanosecond
				if err := e.RecoverApps(store, saved, "startup"); err != nil || starts != 5 || saved.HasPendingItems() {
					t.Fatalf("handover %v starts=%d", err, starts)
				}
				return
			}
			_, err := e.CloseApps(t.Context(), store, &j, targets, nil)
			if posts != 10 || fault == "save" && !errors.Is(err, os.ErrClosed) || fault == "post" && !errors.Is(err, os.ErrPermission) {
				t.Fatalf("posts=%d err=%v", posts, err)
			}
			for _, app := range j.Reclaim.Apps {
				want := journal.WALCommitted
				if fault == "save" {
					want = journal.WALMutating
				} else if app.PID == 3 {
					want = journal.WALFailed
				}
				if app.Phase != want || (app.Error != "") != (want == journal.WALFailed) {
					t.Fatalf("want %s: %+v", want, app)
				}
			}
		})
	}
}

func TestPostedDeadlineSurvivesHandover(t *testing.T) {
	j := journal.NewSessionJournal("posted")
	sent := time.Now().Add(-time.Minute).UnixNano()
	j.Reclaim.Apps = []journal.AppReclaimEntry{{PID: 1, Phase: journal.WALMutating, CloseRequestedAtUnixNano: sent}}
	e := TierBExecutor{GraceTimeout: time.Hour, Ops: TierBOps{IsAlive: func(uint32, int64) (bool, error) { return true, nil }}}
	if err := e.RecoverApps(nil, &j, "agent"); !errors.Is(err, ErrClosePending) {
		t.Fatal(err)
	}
	e.GraceTimeout = 30 * time.Second
	if err := e.RecoverApps(nil, &j, "watchdog"); err != nil || j.Reclaim.Apps[0].Phase != journal.WALRestored || j.Reclaim.Apps[0].CloseRequestedAtUnixNano != sent {
		t.Fatalf("deadline reset: %+v %v", j, err)
	}
}

func TestImageCacheWithExistingWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.exe")
	writer, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reads := 0
	cache := imageCache{onHash: func() { reads++ }}
	defer cache.Close()
	var previous string
	for _, body := range []string{"old", "new"} {
		if _, err := writer.WriteAt([]byte(body), 0); err != nil {
			t.Fatal(err)
		}
		digest, err := cache.hash(path)
		if err != nil || digest == previous || len(cache.pinned) != 0 {
			t.Fatalf("busy file: digest=%s err=%v", digest, err)
		}
		previous = digest
	}
	if reads != 2 {
		t.Fatalf("reads=%d", reads)
	}
}
