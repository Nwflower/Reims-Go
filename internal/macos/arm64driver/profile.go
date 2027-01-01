// Package arm64driver implements the built-in native FyRun ARM64 vmapple macOS
// guest driver, reusing Reims-Go's single FyRun runtime without QEMU.
package arm64driver

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	DriverID    = driver.BuiltinFyRunArm64DriverID
	VMRoot      = "data/fyrun-arm64/vms"
	profileName = "vm-arm64.json"

	defaultCPUs       = 4
	defaultMemoryMiB  = 4096
	defaultPoolMiB    = 512
	defaultDiskGiB    = 64
	minDiskGiB        = 32
	maxDiskGiB        = 2840
	defaultResolution = "1280x720"
)

var validVMName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

// InstallState tracks a pending or in-progress ARM64 IPSW restore / EACS first boot.
type InstallState struct {
	Stage       string `json:"stage,omitempty"`
	Version     string `json:"version,omitempty"`
	Build       string `json:"build,omitempty"`
	NeedsEACS   bool   `json:"needs_eacs,omitempty"`
	BaseConfig  string `json:"base_config,omitempty"`
	FullConfig  string `json:"full_config,omitempty"`
	LastError   string `json:"last_error,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	UserStopped bool   `json:"user_stopped,omitempty"`
}

// Profile persists a FyRun ARM64 vmapple macOS VM configuration inside its VM directory.
type Profile struct {
	Name         string        `json:"name"`
	CPUs         int           `json:"cpus"`
	MemoryMiB    int           `json:"memory_mib"`
	Disk         string        `json:"disk"`
	Firmware     string        `json:"firmware"`
	Aux          string        `json:"aux"`
	ECID         string        `json:"ecid"`
	ConfigBlob   string        `json:"config_blob,omitempty"`
	Resolution   string        `json:"resolution,omitempty"`
	Network      bool          `json:"network"`
	MACAddress   string        `json:"mac_address,omitempty"`
	SSHPort      int           `json:"ssh_port,omitempty"`
	Audio        bool          `json:"audio"`
	Borderless   bool          `json:"borderless,omitempty"`
	PoolMiB      int           `json:"pool_mib,omitempty"`
	InstallState *InstallState `json:"install_state,omitempty"`
}

func vmRootDir(dataRoot string) string {
	return filepath.Join(dataRoot, filepath.FromSlash(VMRoot))
}

func resolveLocalOrAbs(vmDir, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return p
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(vmDir, p)
	}
	return windowsVerbatimIfReserved(p)
}

// windowsVerbatimIfReserved prepends `\\?\` on Windows when a path targets a
// legacy DOS reserved stem such as `aux.img`, `aux.img.trimmed`, or
// `aux.pre-eacs` (written by reims-restore).
func windowsVerbatimIfReserved(p string) string {
	if runtime.GOOS != "windows" || p == "" || strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\`) {
		return p
	}
	base := strings.ToLower(filepath.Base(p))
	if base != "aux" && !strings.HasPrefix(base, "aux.") {
		return p
	}
	dirAbs, err := filepath.Abs(filepath.Dir(p))
	if err != nil {
		return p
	}
	return `\\?\` + dirAbs + `\` + filepath.Base(p)
}

func windowsVerbatimDir(dir string) string {
	if runtime.GOOS != "windows" || dir == "" || strings.HasPrefix(dir, `\\?\`) || strings.HasPrefix(dir, `\\`) {
		return dir
	}
	if abs, err := filepath.Abs(dir); err == nil {
		return `\\?\` + abs
	}
	return dir
}

func readProfile(vmDir string) (Profile, error) {
	raw, err := os.ReadFile(filepath.Join(vmDir, profileName))
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return Profile{}, fmt.Errorf("parse %s: %w", profileName, err)
	}
	if p.Resolution == "" {
		p.Resolution = defaultResolution
	}
	if p.PoolMiB == 0 {
		p.PoolMiB = defaultPoolMiB
	}
	return p, nil
}

func writeProfile(vmDir string, p Profile) error {
	return atomicfile.WriteJSON(filepath.Join(vmDir, profileName), p, 0o600)
}

func (p Profile) media(vmDir string) fyrun.Arm64Media {
	blob := strings.TrimSpace(p.ConfigBlob)
	if blob != "" {
		if idx := strings.LastIndex(blob, "@"); idx > 0 {
			blob = resolveLocalOrAbs(vmDir, blob[:idx]) + blob[idx:]
		} else {
			blob = resolveLocalOrAbs(vmDir, blob)
		}
	}
	return fyrun.Arm64Media{
		CPUs:       p.CPUs,
		MemoryMiB:  p.MemoryMiB,
		Firmware:   resolveLocalOrAbs(vmDir, p.Firmware),
		Aux:        resolveLocalOrAbs(vmDir, p.Aux),
		Disk:       resolveLocalOrAbs(vmDir, p.Disk),
		ECID:       p.ECID,
		ConfigBlob: blob,
		PoolMiB:    p.PoolMiB,
	}
}

func generateECID() (string, error) {
	var buf [8]byte
	for range 4 {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", err
		}
		if v := binary.LittleEndian.Uint64(buf[:]); v != 0 {
			return fmt.Sprintf("0x%016x", v), nil
		}
	}
	return "0xbef438ead01a47b6", nil
}

func generateMAC() (string, error) {
	var buf [3]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", buf[0], buf[1], buf[2]), nil
}

func parseMemoryMiB(val any) (int, error) {
	switch v := val.(type) {
	case nil:
		return 0, nil
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		return int(v), nil
	case string:
		s := strings.ToUpper(strings.TrimSpace(v))
		if s == "" {
			return 0, nil
		}
		mult := 1
		switch {
		case strings.HasSuffix(s, "GIB"):
			mult, s = 1024, strings.TrimSuffix(s, "GIB")
		case strings.HasSuffix(s, "GB"):
			mult, s = 1024, strings.TrimSuffix(s, "GB")
		case strings.HasSuffix(s, "G"):
			mult, s = 1024, strings.TrimSuffix(s, "G")
		case strings.HasSuffix(s, "MIB"):
			s = strings.TrimSuffix(s, "MIB")
		case strings.HasSuffix(s, "MB"):
			s = strings.TrimSuffix(s, "MB")
		case strings.HasSuffix(s, "M"):
			s = strings.TrimSuffix(s, "M")
		}
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return 0, fmt.Errorf("invalid memory value %q", v)
		}
		return n * mult, nil
	default:
		return 0, fmt.Errorf("unsupported memory type %T", val)
	}
}

func parseIntOption(val any) (int, bool, error) {
	switch v := val.(type) {
	case nil:
		return 0, false, nil
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		return int(v), true, nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0, false, nil
		}
		n, err := strconv.Atoi(s)
		return n, err == nil, err
	default:
		return 0, false, fmt.Errorf("expected integer, got %T", val)
	}
}

func parseBoolOption(val any) (bool, bool, error) {
	switch v := val.(type) {
	case nil:
		return false, false, nil
	case bool:
		return v, true, nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return false, false, nil
		}
		b, err := strconv.ParseBool(s)
		return b, err == nil, err
	default:
		return false, false, fmt.Errorf("expected boolean, got %T", val)
	}
}

func formatMemory(mib int) string {
	if mib <= 0 {
		return ""
	}
	if mib%1024 == 0 {
		return fmt.Sprintf("%dG", mib/1024)
	}
	return fmt.Sprintf("%dM", mib)
}

func validateMAC(mac string) error {
	if strings.TrimSpace(mac) == "" {
		return nil
	}
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 || (hw[0]|hw[1]|hw[2]|hw[3]|hw[4]|hw[5]) == 0 {
		return fmt.Errorf("invalid unicast MAC address %q", mac)
	}
	return nil
}

func parseDiskGiB(val any) (int, error) {
	switch v := val.(type) {
	case nil:
		return 0, nil
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case float64:
		return int(v), nil
	case string:
		s := strings.ToUpper(strings.TrimSpace(v))
		if s == "" {
			return 0, nil
		}
		for _, suffix := range []string{"GIB", "GB", "G"} {
			if strings.HasSuffix(s, suffix) {
				s = strings.TrimSpace(strings.TrimSuffix(s, suffix))
				break
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return 0, fmt.Errorf("invalid disk size %q (expected GiB, e.g. 64G)", v)
		}
		return n, nil
	default:
		return 0, fmt.Errorf("unsupported disk size type %T", val)
	}
}

// HasEACSFirstBoot reports whether vmDir holds reims-restore's pre-EACS markers
// indicating the headless first boot has not finished yet.
func HasEACSFirstBoot(vmDir string) bool {
	for _, name := range []string{"isc.pre-eacs", "aux.pre-eacs"} {
		st, err := os.Stat(windowsVerbatimIfReserved(filepath.Join(vmDir, name)))
		if err != nil || !st.Mode().IsRegular() {
			return false
		}
	}
	return true
}

// Inventory lists registered FyRun ARM64 VMs even when the driver plugin is inactive.
func Inventory(dataRoot string) ([]driver.VMInfo, error) {
	if strings.TrimSpace(dataRoot) == "" {
		return nil, nil
	}
	d := New(func() config.Config { return config.Config{DataRoot: dataRoot} }, driver.ConsoleFrameImages{})
	vms, err := d.List(nil)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return vms, err
}
