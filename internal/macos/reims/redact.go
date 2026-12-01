package reims

import "github.com/Nwflower/reims-go/internal/host"

// RedactLogLine preserves the engine package API while sharing the host redactor.
func RedactLogLine(line string) string { return host.RedactLine(line) }

// RedactText applies RedactLogLine across a multi-line text block.
func RedactText(s string) string { return host.RedactText(s) }
