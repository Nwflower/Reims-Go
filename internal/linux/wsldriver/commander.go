// Package wsldriver implements the Windows Subsystem for Linux (WSL) guest
// driver contract (driver.Driver + driver.CreatePlanProvider) with strict
// read-only discovery of host distros and dual-proof ownership protection.
package wsldriver

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/Nwflower/reims-go/internal/executil"
)

// LxssEntry holds read-only Windows registry metadata for a registered WSL
// distribution under HKCU\Software\Microsoft\Windows\CurrentVersion\Lxss.
type LxssEntry struct {
	GUID     string
	Name     string
	BasePath string
	Version  int
}

// LxssInspector reads Windows Lxss registry metadata so ownership checks can
// verify both the Lxss GUID/BasePath and the on-disk owner marker.
type LxssInspector interface {
	Inspect(ctx context.Context) (map[string]LxssEntry, error)
}

// Commander abstracts wsl.exe process execution so unit tests can exercise the
// full driver contract deterministically without touching real host WSL distros.
type Commander interface {
	Run(ctx context.Context, args ...string) (stdout []byte, stderr []byte, err error)
	StartKeepalive(ctx context.Context, distro string) (stop func(), err error)
}

type execCommander struct {
	exe string
}

func (c execCommander) exePath() string {
	if strings.TrimSpace(c.exe) != "" {
		return c.exe
	}
	return "wsl.exe"
}

func (c execCommander) Run(ctx context.Context, args ...string) ([]byte, []byte, error) {
	cmd := executil.CommandHidden(ctx, c.exePath(), args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

// StartKeepalive launches a hidden-console POSIX keepalive loop inside distro
// (compatible with BusyBox/Alpine as well as GNU coreutils) so WSL2 does not
// automatically stop the distro after an idle timeout.
func (c execCommander) StartKeepalive(ctx context.Context, distro string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	keepCtx, cancel := context.WithCancel(context.Background())
	cmd := executil.CommandHidden(keepCtx, c.exePath(), "-d", distro, "--exec", "sh", "-c", "while true; do sleep 3600; done")
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(done)
	}()
	// Confirm the keepalive process does not exit immediately on startup.
	select {
	case err := <-done:
		cancel()
		detail := strings.TrimSpace(decodeWSLOutput(errBuf.Bytes()))
		if detail != "" {
			return nil, fmt.Errorf("wsl keepalive exited immediately: %s (%v)", detail, err)
		}
		return nil, fmt.Errorf("wsl keepalive exited immediately: %v", err)
	case <-time.After(100 * time.Millisecond):
	case <-ctx.Done():
		cancel()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		})
	}, nil
}

// decodeWSLOutput decodes raw stdout/stderr bytes from wsl.exe into clean UTF-8.
// Windows wsl.exe emits UTF-16LE (with or without BOM) for management commands
// on Windows 10/11, while some commands or wrapped shells emit UTF-8.
func decodeWSLOutput(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	switch {
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		text = decodeUTF16(raw[2:], binary.LittleEndian)
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		text = decodeUTF16(raw[2:], binary.BigEndian)
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		text = string(raw[3:])
	case looksLikeUTF16LE(raw):
		text = decodeUTF16(raw, binary.LittleEndian)
	default:
		text = string(raw)
	}
	text = strings.ReplaceAll(text, "\x00", "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	return strings.TrimPrefix(text, "\uFEFF")
}

func looksLikeUTF16LE(raw []byte) bool {
	if len(raw) < 2 || len(raw)%2 != 0 {
		return false
	}
	oddNulls := 0
	evenNulls := 0
	pairs := len(raw) / 2
	for i := 0; i < len(raw); i += 2 {
		if raw[i] == 0 {
			evenNulls++
		}
		if raw[i+1] == 0 {
			oddNulls++
		}
	}
	return oddNulls > 0 && oddNulls*2 >= pairs && oddNulls > evenNulls
}

func decodeUTF16(raw []byte, order binary.ByteOrder) string {
	n := len(raw) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = order.Uint16(raw[i*2 : i*2+2])
	}
	return string(utf16.Decode(u16))
}

// DistroEntry represents one row parsed from `wsl --list --verbose`.
type DistroEntry struct {
	Name    string
	State   string // normalized: "running" | "stopped" | "starting" | "stopping"
	Version int    // 1 or 2
	Default bool
}

// parseListVerbose parses decoded `wsl --list --verbose` text into structured
// entries. It tolerates English and localized column headers, leading '*'
// default markers, and varying column spacing.
func parseListVerbose(output string) []DistroEntry {
	lines := strings.Split(output, "\n")
	var out []DistroEntry
	headerSkipped := false
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		isDefault := false
		if strings.HasPrefix(line, "*") {
			isDefault = true
			line = strings.TrimSpace(strings.TrimPrefix(line, "*"))
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		ver, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || (ver != 1 && ver != 2) {
			headerSkipped = true
			continue
		}
		if !headerSkipped && strings.EqualFold(fields[0], "NAME") {
			headerSkipped = true
			continue
		}
		headerSkipped = true
		state := normalizeWSLState(fields[len(fields)-2])
		name := strings.Join(fields[:len(fields)-2], " ")
		if name == "" {
			continue
		}
		out = append(out, DistroEntry{
			Name:    name,
			State:   state,
			Version: ver,
			Default: isDefault,
		})
	}
	return out
}

func normalizeWSLState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running":
		return "running"
	case "stopped":
		return "stopped"
	case "installing", "converting":
		return "starting"
	case "uninstalling":
		return "stopping"
	default:
		return "stopped"
	}
}

func normalizeLxssPath(raw string) string {
	p := strings.TrimSpace(raw)
	p = strings.TrimPrefix(p, `\\?\`)
	if p == "" {
		return ""
	}
	return strings.TrimRight(p, `\/`)
}
