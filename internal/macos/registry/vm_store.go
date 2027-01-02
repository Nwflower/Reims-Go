package registry

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// VMConfig is an open TOML document. Tables are map[string]any, arrays []any,
// and integers int64. Change individual fields in place to keep extensions,
// including [[usb]], [[host_disk]] and [[network.forwards]] entries.
type VMConfig map[string]any

// Table returns the existing table, or nil for an absent or non-table value.
func (c VMConfig) Table(name string) map[string]any {
	t, _ := c[name].(map[string]any)
	return t
}

func (c VMConfig) controller() string {
	q := c.Table("q35")
	for _, value := range []any{q["disk_controller"], q["storage_bus"], c["storage_bus"]} {
		if v, ok := value.(string); ok && v != "" {
			return strings.ToLower(v)
		}
	}
	return "ahci" // pre-NVMe ctl never recorded its SATA default
}

func (c VMConfig) midInstallSATA() bool {
	installer, _ := c.Table("q35")["installer"].(string)
	bus := c.controller()
	return installer != "" && (bus == "sata" || bus == "ahci")
}

// CanAutoNVMe follows ctl's moves_to_nvme rule. Never override an explicit
// controller choice or change the boot path during an installation.
func (c VMConfig) CanAutoNVMe() bool {
	q := c.Table("q35")
	return q != nil && q["disk_controller"] == nil && q["storage_bus"] == nil && c["storage_bus"] == nil && q["installer"] == nil
}

// ReadVMConfig returns a fresh snapshot with legacy fields normalized only
// in memory. No migration is saved until an explicit write.
func ReadVMConfig(vmDir string) (VMConfig, error) {
	_, c, err := loadVM(vmDir)
	return c, err
}

func loadVM(vmDir string) ([]byte, VMConfig, error) {
	if strings.TrimSpace(vmDir) == "" {
		return nil, nil, errors.New("VM directory is required")
	}
	path := filepath.Join(vmDir, "vm.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var c VMConfig
	if err := toml.Unmarshal(quoteLargeECID(raw), &c); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := migrate(c); err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	return raw, c, nil
}

// CreateVMConfig publishes a new VM in an existing directory. It never
// overwrites an existing configuration or implicitly registers the VM.
func (s Store) CreateVMConfig(ctx context.Context, vmDir string, c VMConfig) error {
	return s.createConfig(ctx, vmDir, c, false)
}

func (s Store) CreateFyRunConfig(ctx context.Context, vmDir string, c VMConfig) error {
	return s.createConfig(ctx, vmDir, c, true)
}

func (s Store) createConfig(ctx context.Context, vmDir string, c VMConfig, fyRun bool) error {
	return writeVM(ctx, s.Dir, vmDir, true, fyRun, func(dst VMConfig) error {
		data, err := toml.Marshal(c)
		if err != nil {
			return err
		}
		return toml.Unmarshal(data, &dst)
	})
}

// UpdateVMConfig locks the registry then the VM, reloads vm.toml, and publishes
// only a successful mutation. The callback must not take more registry/VM locks.
func (s Store) UpdateVMConfig(ctx context.Context, vmDir string, change func(VMConfig) error) error {
	return writeVM(ctx, s.Dir, vmDir, false, false, change)
}

var (
	ErrSuspended         = errors.New("cannot change settings while a suspended or partial state exists")
	ErrActiveVM          = errors.New("cannot change settings while the VM process is active")
	ErrInstallerAttached = errors.New("eject installer before moving the SATA disk to NVMe")
)

func writeVM(ctx context.Context, dir, vmDir string, create, fyRun bool, change func(VMConfig) error) error {
	if strings.TrimSpace(vmDir) == "" {
		return errors.New("VM directory is required")
	}
	return withLocks(ctx, dir, vmDir, func() error {
		path := filepath.Join(vmDir, "vm.toml")
		state, err := inspectMarkers(vmDir)
		if err != nil {
			return err
		}
		if state.Suspended() {
			return ErrSuspended
		}
		if state.ActivePID {
			return ErrActiveVM
		}
		var raw []byte
		c := VMConfig{}
		if create {
			if _, err := os.Lstat(path); err == nil {
				return fmt.Errorf("%s: %w", path, os.ErrExist)
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else {
			raw, c, err = loadVM(vmDir)
			if err != nil {
				return err
			}
		}
		installing := c.midInstallSATA()
		var extras *fyExtras
		if fyRun {
			extras, err = loadFyExtras(vmDir, c)
			if err != nil {
				return err
			}
		}
		if err := change(c); err != nil {
			return err
		}
		if installing && c.controller() == "nvme" {
			return ErrInstallerAttached
		}
		if err := migrate(c); err != nil {
			return err
		}
		if err := validateConfig(c); err != nil {
			return fmt.Errorf("save %s: %w", path, err)
		}
		if extras != nil {
			return extras.save(ctx, vmDir, raw, c)
		}
		return publish(ctx, path, raw, c)
	})
}

// InsertMedia replaces the attached installer. As in vm.toml, a relative
// installer path is resolved against the VM directory.
func (s Store) InsertMedia(ctx context.Context, vmDir, path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("installer path is required")
	}
	return s.setMedia(ctx, vmDir, path)
}

// EjectMedia detaches the installer without touching the image or controller.
func (s Store) EjectMedia(ctx context.Context, vmDir string) error {
	return s.setMedia(ctx, vmDir, "")
}

func (s Store) setMedia(ctx context.Context, vmDir, path string) error {
	return s.UpdateVMConfig(ctx, vmDir, func(c VMConfig) error {
		q := c.Table("q35")
		if q == nil {
			return errors.New("installer requires [q35] settings")
		}
		if path == "" {
			delete(q, "installer")
		} else {
			q["installer"] = path
		}
		return nil
	})
}

var macAddress = regexp.MustCompile(`^(?:[a-fA-F0-9]{2}[:-]){5}[a-fA-F0-9]{2}$`)

type savedNetwork struct {
	Enabled  bool
	MAC      *string
	SSH      uint16 `toml:"ssh_port"`
	Forwards []struct {
		Protocol, Bind string
		Host           uint16  `toml:"host_port"`
		Guest          uint16  `toml:"guest_port"`
		Address        *string `toml:"guest_addr"`
	}
}

func (n savedNetwork) check() error {
	if n.MAC != nil && !macAddress.MatchString(*n.MAC) {
		return errors.New("invalid network.mac")
	}
	type binding struct {
		protocol string
		port     uint16
	}
	seen := map[binding]bool{{"tcp", n.SSH}: true}
	for _, f := range n.Forwards {
		if f.Protocol == "" {
			f.Protocol = "tcp"
		}
		if f.Host == 0 || f.Guest == 0 || (f.Protocol != "tcp" && f.Protocol != "udp") ||
			(f.Bind != "" && f.Bind != "loopback" && f.Bind != "all") {
			return errors.New("invalid network port forward")
		}
		if f.Address != nil {
			ip, err := netip.ParseAddr(*f.Address)
			if err != nil || !ip.Is4() {
				return errors.New("invalid forward guest_addr")
			}
		}
		b := binding{f.Protocol, f.Host}
		if seen[b] {
			return fmt.Errorf("duplicate host forward %s:%d", b.protocol, b.port)
		}
		seen[b] = true
	}
	return nil
}

func validateConfig(c VMConfig) error {
	raw, err := toml.Marshal(c)
	if err != nil {
		return err
	}
	var settings struct {
		Name, Profile, Disk string
		CPUs                uint32
		Memory              uint64            `toml:"memory_mib"`
		Threads             *uint32           `toml:"threads_per_core"`
		StopTimeout         uint64            `toml:"stop_timeout_secs"`
		ExtraArgs           []string          `toml:"extra_args"`
		ExtraEnv            map[string]string `toml:"extra_env"`
		Network             savedNetwork
		Audio               struct {
			Enabled                bool
			Input, Output, Backend string
		}
		Display struct {
			Count      *uint32
			Borderless bool
			Resolution string
			Refresh    *float64 `toml:"refresh_rate"`
		}
		Q35 *struct {
			Installer    *string
			OpenCore     string
			FirmwareCode string `toml:"firmware_code"`
			FirmwareVars string `toml:"firmware_vars"`
			DiskPort     uint32 `toml:"disk_port"`
			Controller   string `toml:"disk_controller"`
		}
	}
	if err := toml.Unmarshal(raw, &settings); err != nil {
		return err
	}
	if !validName.MatchString(settings.Name) || settings.Disk == "" {
		return errors.New("invalid VM name or system disk")
	}
	if err := settings.Network.check(); err != nil {
		return err
	}
	if n := settings.Display.Count; n != nil && (*n < 1 || *n > 4) {
		return errors.New("invalid display.count")
	}
	if hz := settings.Display.Refresh; hz != nil && (math.IsNaN(*hz) || *hz < 1 || *hz > 1000) {
		return errors.New("invalid display.refresh_rate")
	}
	if settings.CPUs < 1 || settings.CPUs > 256 || settings.Memory < 2048 {
		return errors.New("expected 1–256 CPUs and at least 2048 MiB")
	}
	if t := settings.Threads; t != nil && (settings.Profile != "q35-x86_64" || (*t != 1 && *t != 2) || settings.CPUs%*t != 0) {
		return errors.New("invalid threads_per_core")
	}
	switch settings.Profile {
	case "q35-x86_64":
		if q := settings.Q35; q == nil || q.OpenCore == "" || q.FirmwareCode == "" || q.FirmwareVars == "" {
			return errors.New("missing [q35] boot image or firmware settings")
		}
		if settings.Q35.Installer != nil && settings.Memory < 3072 {
			return errors.New("installer requires at least 3072 MiB")
		}
		switch settings.Q35.Controller {
		case "", "ahci", "nvme", "virtio":
		default:
			return errors.New("invalid disk_controller")
		}
	case "vmapple-arm64":
		apple := c.Table("vmapple")
		if aux, _ := apple["aux"].(string); aux == "" || apple["ecid"] == nil {
			return errors.New("missing [vmapple] aux or ecid")
		}
	default:
		return errors.New("unknown VM profile")
	}
	return nil
}
