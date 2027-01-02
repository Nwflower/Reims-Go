package registry

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2/unstable"
)

// Only ctl's explicitly retired keys may disappear during migration. In
// particular display.refresh is not the newer display.refresh_rate setting.
func migrate(c VMConfig) error {
	delete(c, "video_acceleration")
	delete(c, "qemu")
	q := c.Table("q35")
	for _, key := range []string{"installer_kind", "osk", "accel", "cpu", "graphics_rom", "keep_opencore"} {
		delete(q, key)
	}
	display := c.Table("display")
	delete(display, "hidpi")
	delete(display, "refresh")
	if n, ok := display["count"].(int64); ok && n > 4 && n <= 8 {
		display["count"] = int64(4)
	}
	if c["graphics"] == "apple-gfx" {
		c["graphics"] = "reims-vgpu"
	}
	network := c.Table("network")
	if network["ssh_port"] == int64(0) {
		delete(network, "ssh_port")
	}
	audio := c.Table("audio")
	for _, k := range []string{"input", "output"} {
		if s, ok := audio[k].(string); ok && (strings.EqualFold(s, "off") || strings.EqualFold(s, "default")) {
			audio[k] = strings.ToLower(s)
		}
	}
	apple := c.Table("vmapple")
	if value, ok := apple["ecid"]; ok {
		switch value.(type) {
		case int64, uint64, string:
		default:
			return errors.New("invalid vmapple.ecid")
		}
		s := strings.TrimSpace(fmt.Sprint(value))
		base := 10
		if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
			base = 16
			s = s[2:]
		}
		id, err := strconv.ParseUint(s, base, 64)
		if err != nil {
			return errors.New("invalid vmapple.ecid")
		}
		apple["ecid"] = fmt.Sprintf("0x%016x", id)
	}
	return nil
}

// Older ctl wrote unsigned ECIDs above the TOML signed integer range. Quote
// just the parser-identified token, never matching a comment or a string.
func quoteLargeECID(raw []byte) []byte {
	if !bytes.Contains(raw, []byte("ecid")) {
		return raw
	}
	var p unstable.Parser
	p.Reset(raw)
	var table []string
	for p.NextExpression() {
		n := p.Expression()
		if n.Kind != unstable.KeyValue {
			table = keyParts(n)
			continue
		}
		if n.Value().Kind != unstable.Integer || !slices.Equal(append(table, keyParts(n)...), []string{"vmapple", "ecid"}) {
			continue
		}
		span := n.Value().Raw
		id, err := strconv.ParseUint(strings.TrimPrefix(string(p.Raw(span)), "+"), 0, 64)
		if err != nil || id <= math.MaxInt64 {
			return raw
		}
		out := bytes.Clone(raw[:span.Offset])
		out = fmt.Appendf(out, "\"0x%016x\"", id)
		return append(out, raw[span.Offset+span.Length:]...)
	}
	return raw
}

// GPUChoice is a resolved host picker entry. ProbedThrough lists additional
// manifests whose mixed-driver probes also yielded this adapter.
type GPUChoice struct {
	DriverFile, Name, PCI                            string
	VendorID, DeviceID                               uint32
	ProbedThrough                                    []string
	SharedDriver, SharedIDs, Twin, CPU, PastManifest bool
}

// MigrateGPU implements ctl migrations 5 and 6 for a caller-supplied host
// inventory. Probe outside the locks. A missing or ambiguous match leaves the
// user's settings alone. Call inside UpdateVMConfig to commit with other edits.
func (c VMConfig) MigrateGPU(choices []GPUChoice) bool {
	gpu := c.Table("gpu")
	file, _ := gpu["driver_file"].(string)
	name, _ := gpu["name"].(string)
	if file == "" || name == "" || gpu["select"] != nil {
		return false
	}
	for _, mixed := range []bool{false, true} {
		var match *GPUChoice
		for i := range choices {
			g := &choices[i]
			through := g.DriverFile == file
			if mixed {
				through = slices.Contains(g.ProbedThrough, file)
			}
			if !through || g.Name != name || gpu["device_id"] != nil && gpu["device_id"] != int64(g.DeviceID) {
				continue
			}
			if match != nil {
				match = nil
				break
			}
			match = g
		}
		if match == nil || !match.PastManifest && (match.CPU || match.SharedIDs) {
			continue
		}
		if mixed {
			count := 0
			for _, g := range choices {
				if g.VendorID == match.VendorID && g.DeviceID == match.DeviceID {
					count++
				}
			}
			if count != 1 {
				continue
			}
		}
		gpu["driver_file"] = match.DriverFile
		gpu["select"] = fmt.Sprintf("%04x:%04x", match.VendorID, match.DeviceID)
		delete(gpu, "device_id")
		delete(gpu, "pci")
		if match.SharedDriver {
			gpu["device_id"] = int64(match.DeviceID)
		}
		if match.Twin && match.PCI != "" {
			gpu["pci"] = match.PCI
		}
		return true
	}
	return false
}
