package vmuse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/thumb"
	p "github.com/Nwflower/reims-go/pkg/pluginproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFreshCanonicalUsesEqualFold(t *testing.T) {
	var c Cache
	rows := []driver.VMListItem{{DriverID: "one", Name: "Σ"}, {DriverID: "two", Name: "ς"}}
	if c.Canonical("ς", rows[:1], 1) != "one:Σ" || c.Canonical("Σ", rows, 2) != "" {
		t.Fatal("cross-driver collision")
	}
}
func TestHeldRotationAndLateCompletion(t *testing.T) {
	row := fixture(t)
	b, err := BindLive(row, Scope{})
	if err != nil {
		t.Fatal(err)
	}
	next := b
	next.Process.CreateTime100ns++
	h := HeldMap{}
	var old, newKeys []string
	h.Note("p", "k", "shift", false, true, func(_ context.Context, k, _ []string) error { old = k; return ErrEnded }, b)
	_, _, gen := h.Snapshot("p", "k")
	retire := h.Note("p", "k", "ctrl", false, true, func(_ context.Context, k, _ []string) error { newKeys = k; return nil }, next)
	if retire == nil || !errors.Is(retire(t.Context()), ErrEnded) || h.Drop("p", "k", []string{"ctrl"}, nil, gen) {
		t.Fatal("old completion crossed instances")
	}
	h.Note("p", "k", "ctrl", false, false, nil, b)
	keys, buttons, _ := h.Snapshot("p", "k")
	if err := h["p"]["k"].Release(t.Context(), keys, buttons); err != nil || !slices.Equal(old, []string{"shift"}) || !slices.Equal(newKeys, []string{"ctrl"}) {
		t.Fatal(old, newKeys, err)
	}
	other := next
	other.Scope.ConsoleGen++
	if h["p"]["k"].Matches(other) {
		t.Fatal("console generation ignored")
	}
}
func TestBatchChargesOnlyAttemptedSteps(t *testing.T) {
	for _, mode := range []string{"cancel", "invalid", "capture", "prepaid", "success"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &slider{ctx: ctx}
			g := s.guard()
			count, want := 0, 6
			g.Charge = func() error { count++; return nil }
			plan := sliderPlan(t)
			switch mode {
			case "prepaid":
				g.FirstCharged = true
				count = 1
			case "cancel":
				s.onInput = cancel
				want = 1
			case "invalid":
				plan.steps[2].X = 900
				want = 0
			case "capture":
				plan.steps[0], plan.steps[1] = plan.steps[1], plan.steps[0]
				plan.steps[2].X = 900
				want = 0
			}
			out, err := plan.Run(s, t.TempDir(), g)
			if count != want || (err == nil) != (mode == "success" || mode == "prepaid") || out.Executed > count {
				t.Fatal(out, count, err)
			}
		})
	}
}
func TestCompleteBatchEnvelopeBudget(t *testing.T) {
	out := p.ConsoleBatchResult{OperationID: "op", ReleaseState: p.Released, Frames: []p.ScreenshotResult{{Data: "x"}}}
	raw, _ := json.Marshal(out)
	out.Frames[0].Data += strings.Repeat("a", MaxImageBytes-len(raw))
	if err := checkBatchSize(out); err != nil {
		t.Fatal(err)
	}
	out.Frames[0].Data += "a"
	if err := checkBatchSize(out); !errors.Is(err, thumb.ErrImageBudget) {
		t.Fatal(err)
	}
}
func TestCaptureCleanupLateWriteAndScavenge(t *testing.T) {
	dir := t.TempDir()
	path, cleanup, err := NewCapture(dir)
	if err != nil {
		t.Fatal(err)
	}
	cleanup(true)
	if err := os.WriteFile(path, []byte("late"), 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("late file remains")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Seed a previous process's files before the first capture in this directory.
	dir = t.TempDir()
	base := filepath.Join(dir, captureSubdir)
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(base, "shot-"+strings.Repeat("B", 26)+".frame")
	if err := os.WriteFile(old, nil, 0600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(filepath.Dir(old), "other.frame")
	if err := os.WriteFile(foreign, nil, 0600); err != nil {
		t.Fatal(err)
	}
	then := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{old, foreign} {
		if err := os.Chtimes(p, then, then); err != nil {
			t.Fatal(err)
		}
	}
	_, clean, err := NewCapture(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer clean(false)
	deadline = time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(old); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stale capture remains")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureSweepDoesNotBlockOrRepeat(t *testing.T) {
	dir := t.TempDir()
	entered, unblock, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	s := captureSweeper{sweep: func(_ *os.Root, _ time.Time) {
		if calls.Add(1) == 1 {
			close(entered)
			<-unblock
			close(finished)
		}
	}}
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	capture := func() error {
		path, clean, err := s.newCapture(dir)
		if err != nil {
			return err
		}
		clean(false)
		if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("current capture not removed immediately")
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- capture() }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("sweep not started")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("capture waited on history")
	}
	if err := capture(); err != nil {
		t.Fatal(err)
	}
	release()
	<-finished
	if err := capture(); err != nil {
		t.Fatal(err)
	}
	if _, busy := s.active.Load(filepath.Join(dir, captureSubdir)); !busy || calls.Load() != 1 {
		t.Fatal("sweep not throttled")
	}
}

func TestTransportSuccessPreservesBatchFailure(t *testing.T) {
	r := NewRecorder(8, true)
	for _, tc := range []struct {
		err         error
		state, code string
	}{
		{context.Canceled, p.Released, "canceled"}, {context.DeadlineExceeded, p.Released, "timeout"}, {errors.New("sensitive detail"), p.Released, "step_failed"}, {context.Canceled, p.ReleaseUnconfirmed, p.ReleaseUnconfirmed},
	} {
		tr := r.Start("host/console.batch")
		tr.BindCaller(r.AdvanceRoot(1), "plugin")
		ctx := WithTrace(t.Context(), tr)
		out := p.ConsoleBatchResult{Executed: 1, ReleaseState: tc.state, Error: BatchFailure(tc.err, tc.state)}
		action, detail, err := HostAudit(ctx, "host/console.batch", out, nil)
		tr.Finish(nil)
		record := r.Recent(1)[0]
		if err != nil || action != "HOST_API_ERROR" || detail != "host/console.batch "+tc.code || record.OK || record.ErrorCode != tc.code {
			t.Fatal(tc, action, detail, err, record)
		}
	}
}

func TestHeldRotationRetriesAndFencesOnlyOriginal(t *testing.T) {
	row := fixture(t)
	b, err := BindLive(row, Scope{})
	if err != nil {
		t.Fatal(err)
	}
	b.Process.CreateTime100ns += 100
	defer blocked.Delete(b.Process)
	next := b
	next.Process.CreateTime100ns++
	for _, fail := range []bool{false, true} {
		h := HeldMap{}
		calls := 0
		h.Note("p", "k", "shift", false, true, func(ctx context.Context, k, _ []string) error {
			calls++
			if _, ok := ctx.Deadline(); !ok || !slices.Equal(k, []string{"shift"}) {
				t.Fatal("invalid recovery", k)
			}
			if fail || calls == 1 {
				return errors.New("lost reply")
			}
			return nil
		}, b)
		retire := h.Note("p", "k", "ctrl", false, true, nil, next)
		if err := retire(t.Context()); (err != nil) != fail || calls != 2 || (b.Process.Writable() != nil) != fail || next.Process.Writable() != nil {
			t.Fatal(err, calls, fail)
		}
		if keys, _, _ := h.Snapshot("p", "k"); !slices.Equal(keys, []string{"ctrl"}) {
			t.Fatal(keys)
		}
	}
}

func TestCaptureSweepAllPages(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	old := time.Now().Add(-2 * time.Hour)
	write := func(name string, expired bool) {
		t.Helper()
		if err := root.WriteFile(name, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if expired {
			if err := root.Chtimes(name, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := range 130 {
		write(fmt.Sprintf("other-%03d.frame", i), true)
	}
	fresh := "shot-" + strings.Repeat("A", 26) + ".frame"
	write(fresh, false)
	// Even on filesystems with unordered directory traversal at least one
	// stale candidate must land past the first page.
	var stale []string
	for i := range 129 {
		name := "shot-" + strings.Repeat("Z", 24) + string(rune('A'+i/26)) + string(rune('A'+i%26)) + ".frame"
		write(name, true)
		stale = append(stale, name)
	}
	sweepCaptures(root, time.Now().Add(-time.Hour))
	for _, name := range stale {
		if _, err := root.Stat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(name, err)
		}
	}
	for _, name := range []string{fresh, "other-129.frame"} {
		if _, err := root.Stat(name); err != nil {
			t.Fatal(err)
		}
	}
}
