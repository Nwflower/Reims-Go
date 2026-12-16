package cli

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/guest"
)

func TestParseVMStartAndResumeHeadlessArgs(t *testing.T) {
	driverID, name, wait, headless, err := parseVMStartArgs([]string{"start", "--driver", driver.BuiltinReimsMacOSDriverID, "--wait", "--headless", "dev-mac"})
	if err != nil {
		t.Fatalf("parseVMStartArgs error = %v", err)
	}
	if driverID != driver.BuiltinReimsMacOSDriverID || name != "dev-mac" || !wait || !headless {
		t.Fatalf("parseVMStartArgs = (%q, %q, %t, %t)", driverID, name, wait, headless)
	}

	driverID, name, wait, headless, err = parseVMStartArgs([]string{"start", "dev-mac"})
	if err != nil || driverID != "" || name != "dev-mac" || wait || headless {
		t.Fatalf("default parseVMStartArgs = (%q, %q, %t, %t, %v)", driverID, name, wait, headless, err)
	}

	driverID, name, headless, err = parseVMResumeArgs([]string{"resume", "--headless", "dev-mac"})
	if err != nil || driverID != "" || name != "dev-mac" || !headless {
		t.Fatalf("parseVMResumeArgs = (%q, %q, %t, %v)", driverID, name, headless, err)
	}

	driverID, name, headless, err = parseVMResumeArgs([]string{"resume", "dev-mac"})
	if err != nil || driverID != "" || name != "dev-mac" || headless {
		t.Fatalf("default parseVMResumeArgs = (%q, %q, %t, %v)", driverID, name, headless, err)
	}

	driverID, name, headless, err = parseVMWatchInstallArgs([]string{"watch-install", "--driver", driver.BuiltinStambhaDriverID, "--headless", "arm1"})
	if err != nil || driverID != driver.BuiltinStambhaDriverID || name != "arm1" || !headless {
		t.Fatalf("parseVMWatchInstallArgs = (%q, %q, %t, %v)", driverID, name, headless, err)
	}
}

func TestBuildWatchInstallArgsPreservesHeadless(t *testing.T) {
	got := buildWatchInstallArgs(`D:\Data\reims-go`, driver.BuiltinStambhaDriverID, "arm1", true)
	want := []string{"--data-root", `D:\Data\reims-go`, "vm", "watch-install", "--driver", driver.BuiltinStambhaDriverID, "--headless", "arm1"}
	if !slices.Equal(got, want) {
		t.Fatalf("buildWatchInstallArgs headless = %v, want %v", got, want)
	}
}

func TestVMCreateHeadlessPreflightValidation(t *testing.T) {
	cfg := &config.Config{DataRoot: filepath.Join(t.TempDir(), "data-root")}

	t.Run("reims-macos requires --start", func(t *testing.T) {
		err := vmCreate(context.Background(), cfg, i18n.EnUS, []string{"--driver", driver.BuiltinReimsMacOSDriverID, "--headless", "mac"}, false)
		if err == nil || !strings.Contains(err.Error(), "--headless requires --start") {
			t.Fatalf("vmCreate --headless without --start err = %v, want --headless requires --start", err)
		}
	})

	t.Run("apple virtualization rejects --headless even with --start", func(t *testing.T) {
		err := vmCreate(context.Background(), cfg, i18n.EnUS, []string{"--driver", guest.AppleDriverID(), "--start", "--headless", "mac"}, false)
		if err == nil || !strings.Contains(err.Error(), "--headless is not supported by") {
			t.Fatalf("vmCreate apple --start --headless err = %v, want unsupported driver error", err)
		}
	})

	t.Run("third-party driver rejects --headless before creating VM", func(t *testing.T) {
		err := vmCreate(context.Background(), cfg, i18n.EnUS, []string{"--driver", "thirdparty.driver.linux", "--start", "--headless", "ubuntu"}, false)
		if err == nil || !strings.Contains(err.Error(), `headless mode is not supported by driver "thirdparty.driver.linux"`) {
			t.Fatalf("vmCreate sidecar --start --headless err = %v, want unsupported driver error before create", err)
		}
	})
}
