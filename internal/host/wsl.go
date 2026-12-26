package host

import (
	"encoding/binary"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// WSLStatus describes the read-only host availability of Windows Subsystem for
// Linux as a host facility (D6). Probing never installs, starts, or modifies
// any WSL distribution.
type WSLStatus struct {
	State   string `json:"state,omitempty"` // ready | not_ready | unsupported | failed | probing | authorization_required
	Ready   bool   `json:"ready"`
	ExePath string `json:"exe_path,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// ProbeWSL inspects host WSL availability in read-only mode using platform
// build constraints. It never mutates WSL state or installs components.
func ProbeWSL() *WSLStatus {
	return probeWSLPlatform()
}

func decodeWSLProbeOutput(raw []byte) string {
	return strings.TrimSpace(DecodeWSLOutput(raw))
}

// DecodeWSLOutput decodes management command output while preserving whitespace.
func DecodeWSLOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	switch {
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		text = decodeProbeUTF16(raw[2:], binary.LittleEndian)
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		text = decodeProbeUTF16(raw[2:], binary.BigEndian)
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		text = string(raw[3:])
	case probeLooksUTF16LE(raw):
		text = decodeProbeUTF16(raw, binary.LittleEndian)
	default:
		text = string(raw)
	}
	text = strings.ReplaceAll(text, "\x00", "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.TrimPrefix(strings.ReplaceAll(text, "\r", "\n"), "\uFEFF")
}

func probeLooksUTF16LE(raw []byte) bool {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return false
	}
	oddNulls := 0
	evenNulls := 0
	for i := 0; i < len(raw); i += 2 {
		if raw[i] == 0 {
			evenNulls++
		}
		if raw[i+1] == 0 {
			oddNulls++
		}
	}
	// wsl.exe on Windows emits un-BOM'd UTF-16LE. Latin text has many odd NULs;
	// pure CJK output (e.g. "没有已安装的分发\r\n") may only have odd NULs from
	// CRLF or punctuation, or no NULs at all (in which case raw is not valid UTF-8).
	if oddNulls > 0 && oddNulls > evenNulls {
		return decodedUTF16LooksText(decodeProbeUTF16(raw, binary.LittleEndian))
	}
	if !utf8.Valid(raw) {
		return decodedUTF16LooksText(decodeProbeUTF16(raw, binary.LittleEndian))
	}
	return false
}

func decodedUTF16LooksText(s string) bool {
	if s == "" || strings.ContainsRune(s, utf8.RuneError) {
		return false
	}
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || r == 0xFEFF {
			continue
		}
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func decodeProbeUTF16(raw []byte, order binary.ByteOrder) string {
	n := len(raw) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = order.Uint16(raw[i*2 : i*2+2])
	}
	return string(utf16.Decode(u16))
}

// classifyWSLStatusOutput interprets `wsl.exe --status` output so a host with
// WSL installed but zero imported distributions is still reported as Ready,
// while legacy wsl.exe without `--status` triggers a read-only `--list --quiet` fallback.
func classifyWSLStatusOutput(runErr error, raw []byte) (ready bool, needsListFallback bool, detail string) {
	text := decodeWSLProbeOutput(raw)
	lower := strings.ToLower(text)
	if runErr == nil {
		return true, false, ""
	}
	if strings.Contains(lower, "no installed distributions") ||
		strings.Contains(lower, "没有已安装的分发") ||
		strings.Contains(lower, "default version:") ||
		strings.Contains(lower, "默认版本:") ||
		strings.Contains(lower, "默认版本：") {
		return true, false, ""
	}
	if strings.Contains(lower, "invalid command line") ||
		strings.Contains(lower, "unrecognized") ||
		strings.Contains(lower, "无效的命令行") ||
		strings.Contains(lower, "命令行选项无效") {
		return false, true, "wsl.exe does not support --status"
	}
	if text != "" {
		firstLine := strings.Split(text, "\n")[0]
		return false, false, strings.TrimSpace(firstLine)
	}
	return false, false, "wsl.exe --status failed"
}

func classifyWSLListOutput(runErr error, raw []byte) (ready bool, detail string) {
	text := decodeWSLProbeOutput(raw)
	lower := strings.ToLower(text)
	if runErr == nil ||
		strings.Contains(lower, "no installed distributions") ||
		strings.Contains(lower, "没有已安装的分发") {
		return true, ""
	}
	if text != "" {
		return false, strings.TrimSpace(strings.Split(text, "\n")[0])
	}
	return false, "wsl.exe --list --quiet failed"
}
