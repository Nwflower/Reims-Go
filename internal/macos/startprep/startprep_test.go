package startprep

import (
	"fmt"
	"os"
	"slices"

	"github.com/Nwflower/reims-go/internal/macos/reims"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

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

func TestMain(m *testing.M) {
	if os.Getenv("REIMS_VMSTART_TEST_CTL") == "1" {
		if os.Args[1] == "show" {
			fmt.Printf("%s\n  directory  %s\n", os.Args[2], os.Getenv("REIMS_VMSTART_TEST_DIR"))
			os.Exit(0)
		}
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
					Env:    append(os.Environ(), "REIMS_VMSTART_TEST_CTL=1", "REIMS_VMSTART_TEST_DIR="+dir),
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
