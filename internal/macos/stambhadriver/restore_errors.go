package stambhadriver

import (
	"errors"
	"strings"
)

const transferFailure = "ARM macOS SystemOS transfer incomplete; start the VM again to retry the restore"

var errRestoreTransfer = errors.New(transferFailure)

type transferEvidence struct{ incomplete, splat bool }

func (e *transferEvidence) observe(line string) {
	e.incomplete = e.incomplete || strings.Contains(line, "Transfer: incomplete - received")
	e.splat = e.splat || strings.Contains(line, "failed to install splat")
}

// Stela repeats a refused StatusMsg as a fatal summary after a ten-second
// grace period. An unrelated fatal error must still block a destructive retry.
func (e transferEvidence) matchesRefusal(code, lastError string) bool {
	if !e.incomplete || !e.splat || (code != "" && code != "100") {
		return false
	}
	return strings.HasPrefix(lastError, "ARM macOS restore refused:") ||
		strings.HasSuffix(lastError, "STELA FATAL the development install failed: device final status is failure") ||
		strings.HasSuffix(lastError, "STELA FATAL the install failed: device final status is failure")
}

// The final status dictionary can include the entire restore log. Leave it in serial.log.
func conciseInstallError(reason string) string {
	if strings.Contains(reason, "INSTALL REFUSED") {
		reason, _, _ = strings.Cut(reason, ", request:")
	}
	for i := range reason {
		if i >= 240 {
			return reason[:i] + "…"
		}
	}
	return reason
}

func setInstallError(fields map[string]any, reason string) {
	fields["install_error"] = conciseInstallError(reason)
	if reason == transferFailure {
		fields["install_error_kind"] = "transfer_incomplete"
	}
}
