package vmstart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/Nwflower/reims-go/internal/atomicfile"
)

// vmConfigFile is reims-ctl's per-VM settings file, which a VM's directory
// carries beside its disks.
const vmConfigFile = "vm.toml"

// readbackCompatSection is where reims-ctl reads a VM's extra environment.
const readbackCompatSection = "extra_env"

// readbackCompatEnv are reims-vgpu's read-back presentation switches: the
// scanout is drawn instead of copied into the window's image, and each frame is
// read to the host and blitted instead of presented through a Vulkan swapchain.
var readbackCompatEnv = [2][2]string{
	{"REIMS_VGPU_FORCE_SCANOUT_DRAW", "1"},
	{"REIMS_VGPU_READBACK_PRESENT", "1"},
}

// VMCompatConfig is what a VM's vm.toml says about how reims-ctl draws it, for
// the read-back decision: its graphics device and the GPU it is pinned to.
type VMCompatConfig struct {
	// Graphics is the `graphics` value, and HasGraphics whether the file names
	// one at all.
	Graphics    string
	HasGraphics bool
	// GPUDriverFile, GPUDeviceID, GPUSelect and GPUName are the `[gpu]` table's
	// fields, empty where it names none: a VM on `auto` carries none of them.
	GPUDriverFile string
	GPUDeviceID   string
	GPUSelect     string
	GPUName       string
}

// UsesReimsVGPU reports whether reims-ctl draws the VM with reims-vgpu's own
// device, the only one whose window presents by read-back.
//
// A settings file that names no graphics is reims-vgpu's: reims-ctl fills the
// field in when it saves a VM, and settings an older one saved may lack it
// (crates/reims-ctl/src/vm.rs, VmConfig::graphics). So is `apple-gfx`, which
// reims-ctl reads as reims-vgpu (Graphics' serde alias). Only `vmware-svga`
// draws its window in QEMU's own.
func (c VMCompatConfig) UsesReimsVGPU() bool {
	if !c.HasGraphics {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(c.Graphics)) {
	case "reims-vgpu", "apple-gfx":
		return true
	}
	return false
}

// ReadVMCompatConfig reads `dir`'s vm.toml for the read-back decision.
func ReadVMCompatConfig(dir string) (VMCompatConfig, error) {
	if strings.TrimSpace(dir) == "" {
		return VMCompatConfig{}, errors.New("VM directory is empty")
	}
	data, err := os.ReadFile(filepath.Join(dir, vmConfigFile))
	if err != nil {
		return VMCompatConfig{}, err
	}
	return parseVMCompatConfig(string(data)), nil
}

func parseVMCompatConfig(text string) VMCompatConfig {
	var cfg VMCompatConfig
	section := ""
	for _, line := range strings.Split(text, "\n") {
		if name, ok := tableName(line); ok {
			section = name
			continue
		}
		key, value, _, ok := keyValue(line)
		if !ok {
			continue
		}
		switch {
		case section == "" && key == "graphics":
			cfg.Graphics = unquote(value)
			cfg.HasGraphics = cfg.Graphics != ""
		case section == "gpu":
			switch key {
			case "driver_file":
				cfg.GPUDriverFile = unquote(value)
			case "device_id":
				cfg.GPUDeviceID = unquote(value)
			case "select":
				cfg.GPUSelect = unquote(value)
			case "name":
				cfg.GPUName = unquote(value)
			}
		}
	}
	return cfg
}

// ReadbackCompatResult is what EnsureReadbackCompat did.
type ReadbackCompatResult struct {
	// Changed: the file was written.
	Changed bool
	// KeptOff: a switch is in the file turned off by hand ("0"), and was left
	// alone: the VM's owner asked for no read-back.
	KeptOff bool
}

// EnsureReadbackCompat writes reims-vgpu's read-back presentation switches into
// the VM's vm.toml [extra_env], for a VM whose graphics are reims-vgpu's (the
// caller asks UsesReimsVGPU).
//
// It edits the file's text rather than re-encoding the TOML, so every key,
// comment and ordering a person put there stays as it was: the two switches are
// set where they are already there, added to the section where it is, and the
// section is appended where it is not. A switch a person turned off ("0", and a
// trailing comment on its line) is left as it is, and KeptOff says so. The
// rewrite is parsed before it is written: a text the TOML parser refuses is
// never saved, so vm.toml cannot be left unreadable.
func EnsureReadbackCompat(dir string) (ReadbackCompatResult, error) {
	var result ReadbackCompatResult
	if strings.TrimSpace(dir) == "" {
		return result, errors.New("VM directory is empty")
	}
	path := filepath.Join(dir, vmConfigFile)
	data, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	text := string(data)
	if !parseVMCompatConfig(text).UsesReimsVGPU() {
		return result, nil
	}
	updated, changed, keptOff := withReadbackCompatEnv(text)
	if keptOff {
		result.KeptOff = true
		return result, nil
	}
	if !changed {
		return result, nil
	}
	var parsed map[string]any
	if err := toml.Unmarshal([]byte(updated), &parsed); err != nil {
		return result, fmt.Errorf("the updated vm.toml does not parse (%w): left as it was", err)
	}
	if err := atomicfile.Write(path, []byte(updated), 0o600); err != nil {
		return result, err
	}
	result.Changed = true
	return result, nil
}

// withReadbackCompatEnv returns `text` with the switches in its [extra_env]
// section, whether anything changed, and whether a switch is turned off by hand.
func withReadbackCompatEnv(text string) (updated string, changed, keptOff bool) {
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if name, ok := tableName(line); ok && name == readbackCompatSection {
			start = i
			break
		}
	}
	if start < 0 {
		trimmed := strings.TrimRight(text, "\n")
		var b strings.Builder
		b.WriteString(trimmed)
		b.WriteString("\n\n[")
		b.WriteString(readbackCompatSection)
		b.WriteString("]\n")
		for _, pair := range readbackCompatEnv {
			b.WriteString(pair[0])
			b.WriteString(` = "`)
			b.WriteString(pair[1])
			b.WriteString("\"\n")
		}
		return b.String(), true, false
	}
	// The section runs to the next table header.
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if _, ok := tableName(lines[i]); ok {
			end = i
			break
		}
	}
	for _, pair := range readbackCompatEnv {
		found := -1
		for i := start + 1; i < end; i++ {
			key, value, _, ok := keyValue(lines[i])
			if ok && key == pair[0] {
				found = i
				if explicitlyOff(value) {
					return text, false, true
				}
				break
			}
		}
		want := pair[0] + ` = "` + pair[1] + `"`
		switch {
		case found >= 0:
			_, _, comment, _ := keyValue(lines[found])
			if comment != "" {
				want += "  " + comment
			}
			if strings.TrimSpace(lines[found]) != strings.TrimSpace(want) {
				lines[found] = want
				changed = true
			}
		default:
			lines = append(lines[:end], append([]string{want}, lines[end:]...)...)
			end++
			changed = true
		}
	}
	if !changed {
		return text, false, false
	}
	return strings.Join(lines, "\n"), true, false
}

// tableName reads a table header: `[name]`, with the spaces TOML allows inside
// its brackets and a trailing comment after its `]`. It answers no for an array
// of tables (`[[name]]`) and for any other line.
func tableName(line string) (string, bool) {
	trimmed := stripComment(strings.TrimSpace(line))
	if !strings.HasPrefix(trimmed, "[") || !strings.HasSuffix(trimmed, "]") {
		return "", false
	}
	inner := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	if inner == "" || strings.HasPrefix(inner, "[") {
		return "", false
	}
	return inner, true
}

// keyValue reads `key = value # comment` into its parts. A line that is a
// header, blank or a comment has none.
func keyValue(line string) (key, value, comment string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "[") {
		return "", "", "", false
	}
	if i := strings.Index(trimmed, "#"); i >= 0 {
		comment = strings.TrimSpace(trimmed[i:])
		trimmed = strings.TrimSpace(trimmed[:i])
	}
	k, v, found := strings.Cut(trimmed, "=")
	if !found {
		return "", "", "", false
	}
	return strings.TrimSpace(k), strings.TrimSpace(v), comment, true
}

// stripComment returns `line` up to a `#` that starts a comment: one outside a
// quoted string.
func stripComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#':
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

// explicitlyOff reports whether a switch is turned off by hand: "0" or "false",
// quoted or not.
func explicitlyOff(value string) bool {
	v := strings.ToLower(strings.TrimSpace(unquote(strings.TrimSpace(value))))
	return v == "0" || v == "false"
}

// unquote strips a TOML string's quotes, single or double.
func unquote(value string) string {
	if len(value) >= 2 {
		if (value[0] == '"' && value[len(value)-1] == '"') ||
			(value[0] == '\'' && value[len(value)-1] == '\'') {
			return value[1 : len(value)-1]
		}
	}
	return value
}
