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
