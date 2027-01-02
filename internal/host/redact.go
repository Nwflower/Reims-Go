// Host-wide secret and hardware-identifier redaction helpers.
package host

import (
	"regexp"
	"strings"
)

var (
	reLogMac      = regexp.MustCompile(`(?i)\b(mac(?:_?address)?[\s:=]+)["']?[0-9a-f]{2}(?:[:-][0-9a-f]{2}){5}["']?`)
	reLogSerialKV = regexp.MustCompile(`(?i)\b((?:system)?serial(?:_?number)?\s*[:=]\s*|mlb\s*[:=]\s*|(?:sm|system[_-]?)?uuid\s*[:=]\s*|rom\s*[:=]\s*)["']?[A-Za-z0-9-]{8,}["']?`)
	reLogSerialSp = regexp.MustCompile(`(?i)\b(serial\s+(?:is\s+)?)["']?(?-i:[A-Z0-9]{8,})["']?`)
	reLogOSK      = regexp.MustCompile(`(?i)\b(osk\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,"']+)`)
	reLogFyRunOSK = regexp.MustCompile(`(?i)(--applesmc-osk(?:\s+|=))(?:"[^"]*"|'[^']*'|[^\s,"']+)`)
	reLogBearer   = regexp.MustCompile(`(?i)((?:Bearer|Basic|Authorization:\s*token)\s+)[A-Za-z0-9._~+/=-]{16,}`)
	reLogTokenKV  = regexp.MustCompile(`(?i)((?:REIMS_TOKEN|GITHUB_TOKEN|access_token|auth_token|token|"token")\s*[:=]\s*["']?)[A-Za-z0-9._~+/-]{16,}(["']?)`)
)

// RedactLine removes identifiers and credentials before a line is emitted or exported.
func RedactLine(line string) string {
	line = reLogMac.ReplaceAllString(line, "${1}[redacted]")
	line = reLogSerialKV.ReplaceAllString(line, "${1}[redacted]")
	line = reLogSerialSp.ReplaceAllString(line, "${1}[redacted]")
	line = reLogOSK.ReplaceAllString(line, "${1}[redacted]")
	line = reLogFyRunOSK.ReplaceAllString(line, "${1}[redacted]")
	line = reLogBearer.ReplaceAllString(line, "${1}[redacted]")
	line = reLogTokenKV.ReplaceAllString(line, "${1}[redacted]${2}")
	return line
}

// RedactText applies RedactLine across a multi-line log or JSON text block.
func RedactText(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = RedactLine(line)
	}
	return strings.Join(lines, "\n")
}
