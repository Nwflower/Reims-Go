package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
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
}

func TestVMCreateHeadlessRequiresStartForReimsMacOS(t *testing.T) {
	cfg := &config.Config{DataRoot: filepath.Join(t.TempDir(), "data-root")}
	err := vmCreate(context.Background(), cfg, i18n.EnUS, []string{"--driver", driver.BuiltinReimsMacOSDriverID, "--headless", "mac"}, false)
	if err == nil || !strings.Contains(err.Error(), "--headless requires --start") {
		t.Fatalf("vmCreate --headless without --start err = %v, want --headless requires --start", err)
	}
}
