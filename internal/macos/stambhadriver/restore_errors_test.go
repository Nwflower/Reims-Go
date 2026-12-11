package stambhadriver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemOSTransferRetry(t *testing.T) {
	refusal := "DEVELOPMENT INSTALL REFUSED Refused { reason: Refusal(device final status is failure), request: Dict{" + strings.Repeat("x", 190000)
	log := refusal + "Transfer: incomplete - received 1366103874/2415919104 bytes\ninstall_splat [0]D(failed to install splat) }\n"
	for _, bad := range []string{refusal, log + "AMRError: Integer(53)\n", log + "STELA FATAL memory error\n", log + "DeviceAuth get SCRT failed\n", strings.Replace(log, "failed to install splat", "other", 1), strings.Replace(log, "Transfer: incomplete", "complete", 1)} {
		p, err := ParseInstallSerial(strings.NewReader(bad), true, true, "")
		if err != nil || p.FailureReason == transferFailure || p.FailureReason == "" || len(p.FailureReason) > 300 {
			t.Fatalf("unexpected refusal classification: %.250s %v", p.FailureReason, err)
		}
	}
	dir := t.TempDir()
	profile := stambhaProfile{Restore: &stambhaInstall{Started: true, DevelopmentRestore: true, LastError: refusal}}
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	_, _, fields := inspectStambhaInstallState(dir, profile, false)
	if fields["install_error_kind"] != "transfer_incomplete" || fields["restore_retry_pending"] != true || fields["install_error"] != transferFailure {
		t.Fatalf("wrong transfer status: %.300v", fields)
	}
	if err := completeRestore(dir, &profile); err != errRestoreTransfer {
		t.Fatalf("unexpected result %.300v", err)
	}
	if _, err := prepareStartProfile(dir, &profile); err != nil || profile.Restore == nil || profile.Restore.LastError != "" {
		t.Fatalf("retry: %v", err)
	}
}
