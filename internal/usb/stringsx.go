// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import "strings"

// equalFold compares two instance IDs or service names as Windows does.
func equalFold(a, b string) bool { return strings.EqualFold(a, b) }

// indexFold is strings.Index with case folding, for a registry path.
func indexFold(text, part string) int {
	return strings.Index(strings.ToLower(text), strings.ToLower(part))
}

// lastIndexFold is strings.LastIndex with case folding.
func lastIndexFold(text, part string) int {
	return strings.LastIndex(strings.ToLower(text), strings.ToLower(part))
}

// trimNul cuts a NUL-terminated UTF-16 string read from a device property.
func trimNul(s string) string { return strings.TrimRight(s, "\x00") }

// splitNul splits a REG_MULTI_SZ value.
func splitNul(s string) []string {
	var out []string
	for _, part := range strings.Split(s, "\x00") {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
