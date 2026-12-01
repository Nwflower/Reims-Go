package vmstart

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestMain(m *testing.M) {
	if os.Getenv("REIMS_VMSTART_TEST_CTL") == "1" {
		fmt.Println(strings.Join(os.Args[1:], " "))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestPrepareRecoveryBootPicker(t *testing.T) {
	ctl, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		marker    string
		locked    bool
		wantState string
		wantCall  string
	}{
		{"locked enable", "want", true, "want", ""},
		{"locked restore", "restore", true, "restore", ""},
		{"Tahoe enable", "want", false, "on", "update-opencore test-vm --boot-selection=true"},
		{"Tahoe restore", "restore", false, "", "update-opencore test-vm --boot-selection=false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			WriteRecoveryMarker(dir, tc.marker)
			if tc.locked {
				meta := reims.CustomOpenCoreMeta{Schema: 1, LockedOpenCore: true}
				if err := reims.WriteCustomOpenCoreMeta(dir, meta); err != nil {
					t.Fatal(err)
				}
			}
			var logs []string
			p := &Prep{
				Client: &reims.Client{
					Binary: ctl,
					Env:    append(os.Environ(), "REIMS_VMSTART_TEST_CTL=1"),
				},
				SkipWHPXFallback: true,
				log:              func(line string) { logs = append(logs, line) },
			}
			p.Prepare(t.Context(), "test-vm", host.Report{}, &reims.VMDetail{Directory: dir})
			if got := ReadRecoveryMarker(dir); got != tc.wantState {
				t.Errorf("recovery marker = %q, want %q", got, tc.wantState)
			}
			if tc.locked {
				if len(logs) != 1 || !strings.Contains(logs[0], "custom OpenCore is locked") {
					t.Errorf("locked VM logs = %q, want only the skip message", logs)
				}
			} else if !slices.Contains(logs, tc.wantCall) {
				t.Errorf("Tahoe logs = %q, want %q", logs, tc.wantCall)
			}
		})
	}
}

func TestCheckWHPX(t *testing.T) {
	pZh := &Prep{cfg: config.Config{Locale: i18n.ZhCN}}
	pEn := &Prep{cfg: config.Config{Locale: i18n.EnUS}}

	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXReady}); err != nil {
		t.Fatalf("WHPXReady should pass, got %v", err)
	}
	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXNoHypervisor}); err == nil || !strings.Contains(err.Error(), "hypervisorlaunchtype") {
		t.Fatalf("WHPXNoHypervisor (zh-CN) = %v", err)
	}
	if err := pEn.CheckWHPX(host.Report{WHPX: host.WHPXNoHypervisor}); err == nil || !strings.Contains(err.Error(), "unrelated to disk space") {
		t.Fatalf("WHPXNoHypervisor (en-US) = %v", err)
	}
	if err := pZh.CheckWHPX(host.Report{WHPX: host.WHPXMissing}); err == nil || !strings.Contains(err.Error(), "WHPX") {
		t.Fatalf("WHPXMissing (zh-CN) = %v", err)
	}
	if err := pEn.CheckWHPX(host.Report{WHPX: host.WHPXUnsupported}); err == nil || !strings.Contains(err.Error(), "1803") {
		t.Fatalf("WHPXUnsupported (en-US) = %v", err)
	}
}

func TestWaitForCommitMemoryImmediateWhenSufficient(t *testing.T) {
	waited := false
	ok := waitForCommitMemory(
		context.Background(),
		"8G",
		time.Second,
		5*time.Millisecond,
		func() (float64, bool) { return 11.7, true },
		func(float64, float64) { waited = true },
	)
	if !ok {
		t.Fatal("want true when commit memory is already sufficient")
	}
	if waited {
		t.Fatal("onWait should not be called when memory is already sufficient")
	}
}

func TestWaitForCommitMemoryReclaimsAfterExit(t *testing.T) {
	var calls atomic.Int32
	samples := []float64{6.7, 6.7, 11.7}
	var waitCalls int
	var gotAvail, gotNeed float64

	ok := waitForCommitMemory(
		context.Background(),
		"8G",
		time.Second,
		5*time.Millisecond,
		func() (float64, bool) {
			idx := int(calls.Add(1)) - 1
			if idx >= len(samples) {
				idx = len(samples) - 1
			}
			return samples[idx], true
		},
		func(avail, needed float64) {
			waitCalls++
			gotAvail, gotNeed = avail, needed
		},
	)
	if !ok {
		t.Fatal("want true once Windows reclaims commit memory")
	}
	if waitCalls != 1 {
		t.Fatalf("onWait calls = %d, want 1", waitCalls)
	}
	if gotAvail != 6.7 || gotNeed != 8+host.StartMarginGB {
		t.Fatalf("onWait = (%.1f, %.1f), want (6.7, %.1f)", gotAvail, gotNeed, 8+host.StartMarginGB)
	}
}

func TestWaitForCommitMemoryTimeoutAndCancel(t *testing.T) {
	ok := waitForCommitMemory(
		context.Background(),
		"8G",
		30*time.Millisecond,
		5*time.Millisecond,
		func() (float64, bool) { return 6.7, true },
		nil,
	)
	if ok {
		t.Fatal("want false when commit memory stays below threshold")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ok = waitForCommitMemory(
		ctx,
		"8G",
		time.Second,
		5*time.Millisecond,
		func() (float64, bool) { return 6.7, true },
		nil,
	)
	if ok {
		t.Fatal("want false when context is cancelled")
	}

	if !waitForCommitMemory(context.Background(), "8G", time.Second, 5*time.Millisecond, func() (float64, bool) { return 0, false }, nil) {
		t.Fatal("want true when CommitAvailGB probe is unavailable")
	}
}
