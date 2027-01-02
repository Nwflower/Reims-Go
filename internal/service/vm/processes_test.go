package vm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

func TestResolveProcessPreservesRunningOnIndeterminateAliveCheckError(t *testing.T) {
	dir := t.TempDir()
	pid := 4242
	if err := os.WriteFile(filepath.Join(dir, "fyrun.state.json"), []byte(`{"pid":4242,"created_at":123456,"headless":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := driver.VMListItem{
		DriverID: driver.BuiltinReimsMacOSDriverID,
		Name:     "mac",
		Dir:      dir,
		State:    "running",
		PID:      &pid,
	}
	checkImage := func(p int, img string) bool { return p == pid && img == FyRunImage }

	// Indeterminate alive-check error (e.g. transient OpenProcess failure) must
	// NOT downgrade a live VM to stopped.
	got, img := resolveProcessWith(in, func(uint32, int64) (bool, error) {
		return false, errors.New("access denied")
	}, checkImage)
	if got.State != "running" || got.RunningPID() != pid || img != FyRunImage {
		t.Fatalf("indeterminate check downgraded VM: got=%+v image=%q", got, img)
	}

	// Confirmed exit (alive=false, err=nil) DOES transition to stopped.
	stopped, img := resolveProcessWith(in, func(uint32, int64) (bool, error) {
		return false, nil
	}, checkImage)
	if stopped.State != "stopped" || stopped.RunningPID() != 0 || img != QEMUImage {
		t.Fatalf("confirmed exit not downgraded: got=%+v image=%q", stopped, img)
	}
}

func TestProcessLogsPrefersFyRunLogsForStoppedMigratedVM(t *testing.T) {
	dir := t.TempDir()
	logsDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldQemu := filepath.Join(logsDir, "qemu.log")
	newFyRun := filepath.Join(logsDir, "fyrun.log")
	if err := os.WriteFile(oldQemu, []byte("old qemu"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(oldQemu, past, past); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newFyRun, []byte("new fyrun"), 0o600); err != nil {
		t.Fatal(err)
	}

	procLog, serialLog := processLogs(dir, QEMUImage)
	if procLog != newFyRun || serialLog != filepath.Join(logsDir, "fyrun-serial.log") {
		t.Fatalf("stopped migrated VM logs = (%q, %q), want fyrun logs", procLog, serialLog)
	}

	// When qemu.log is newer than fyrun.log, qemu logs remain selected.
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(oldQemu, future, future); err != nil {
		t.Fatal(err)
	}
	procLog, serialLog = processLogs(dir, QEMUImage)
	if procLog != oldQemu || serialLog != filepath.Join(logsDir, "serial.log") {
		t.Fatalf("newer qemu logs = (%q, %q), want qemu logs", procLog, serialLog)
	}
}
