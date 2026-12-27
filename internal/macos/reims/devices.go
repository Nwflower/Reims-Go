package reims

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

// Extra devices are ordinary reims-ctl arguments. Only a complete, canonical
// pair is editable here. User-, plugin- and Guest Tools-owned tokens stay intact.
type ExtraDevice struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	Format string `json:"format,omitempty"`
}

var extraDeviceID = regexp.MustCompile(`^rgx-[a-z2-7]{16}$`)

func (d ExtraDevice) args() []string {
	if d.Kind == "nat" {
		hash := sha256.Sum256([]byte(d.ID))
		mac := fmt.Sprintf("02:%02x:%02x:%02x:%02x:%02x", hash[0], hash[1], hash[2], hash[3], hash[4])
		return []string{"-netdev", "user,id=" + d.ID + ",ipv6=off,net=" + d.Value,
			"-device", "virtio-net-pci,id=" + d.ID + "-nic,netdev=" + d.ID + ",mac=" + mac}
	}
	return []string{"-drive", "id=" + d.ID + ",if=none,format=" + d.Format + ",file=" + EscapeQEMUOptPath(d.Value),
		"-device", "nvme,id=" + d.ID + "-dev,drive=" + d.ID + ",serial=" + d.ID}
}

func extraDeviceAt(args []string) (ExtraDevice, bool) {
	if len(args) < 4 || args[2] != "-device" || (args[0] != "-drive" && args[0] != "-netdev") {
		return ExtraDevice{}, false
	}
	d := ExtraDevice{ID: qemuField(args[1], "id")}
	if !extraDeviceID.MatchString(d.ID) {
		return ExtraDevice{}, false
	}
	if args[0] == "-netdev" {
		d.Kind, d.Value = "nat", qemuField(args[1], "net")
	} else {
		d.Kind, d.Value, d.Format = "disk", filepath.FromSlash(qemuField(args[1], "file")), qemuField(args[1], "format")
		if d.Format != "qcow2" && d.Format != "raw" {
			return ExtraDevice{}, false
		}
	}
	return d, d.Value != "" && slices.Equal(args[:4], d.args())
}

func ExtraDevices(extra string) ([]ExtraDevice, error) {
	args, err := ShellArgs(extra)
	if err != nil {
		return nil, err
	}
	out := []ExtraDevice{}
	for i := 0; i < len(args); i++ {
		if d, ok := extraDeviceAt(args[i:]); ok {
			out = append(out, d)
			i += 3
		}
	}
	return out, nil
}

func detachDevice(extra, id string) (string, bool) {
	args, err := ShellArgs(extra)
	if err != nil {
		return "", false
	}
	for i := 0; i < len(args); i++ {
		if d, ok := extraDeviceAt(args[i:]); ok && d.ID == id {
			return JoinShellArgs(slices.Delete(args, i, i+4)), true
		}
	}
	return "", false
}

func validNATNetwork(value string, devices []ExtraDevice) bool {
	network, err := netip.ParsePrefix(value)
	if err != nil || !network.Addr().Is4() || !network.Addr().IsPrivate() || network.Bits() != 24 ||
		network.Masked() != network || value == "10.0.2.0/24" {
		return false
	}
	return !slices.ContainsFunc(devices, func(d ExtraDevice) bool { return d.Kind == "nat" && d.Value == value })
}

func (c *Client) checkDeviceSupport(ctx context.Context, devices ...string) error {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, c.qemuPath, "-device", "help")
	host.HideConsole(cmd)
	cmd.Env = c.Env
	out, err := cmd.CombinedOutput()
	for _, device := range devices {
		if err != nil || !bytes.Contains(out, []byte(`name "`+device+`"`)) {
			return errors.New(i18n.T(c.Locale, "devices.unsupported", device))
		}
	}
	return nil
}

// ChangeExtraDevice is called under the VM operation lock with a fresh detail.
func (c *Client) ChangeExtraDevice(ctx context.Context, vm VMDetail, action, value string) ([]ExtraDevice, error) {
	if vm.State != "stopped" || vm.Directory == "" {
		return nil, errors.New(i18n.T(c.Locale, "devices.stop"))
	}
	devices, err := ExtraDevices(vm.ExtraArgs)
	if err != nil {
		return nil, err
	}
	var next, created string
	if action == "detach" {
		var ok bool
		next, ok = detachDevice(vm.ExtraArgs, value)
		if !ok {
			return nil, errors.New(i18n.T(c.Locale, "devices.changed"))
		}
	} else {
		d := ExtraDevice{ID: "rgx-" + strings.ToLower(rand.Text()[:16]), Kind: action, Value: strings.TrimSpace(value)}
		var release func()
		switch action {
		case "nat":
			if rec, _ := ReadNetworkRecord(vm.Directory); !rec.Corrupt && rec.Mode == "provider" {
				return nil, errors.New(i18n.T(c.Locale, "devices.provider_only"))
			}
			if !validNATNetwork(d.Value, devices) {
				return nil, errors.New(i18n.T(c.Locale, "devices.subnet"))
			}
			if err = c.checkDeviceSupport(ctx, "virtio-net-pci"); err != nil {
				return nil, err
			}
		case "disk", "new-disk":
			if err = c.checkDeviceSupport(ctx, "nvme"); err != nil {
				return nil, err
			}
			if action == "new-disk" {
				d.Kind = "disk"
				d.Value, err = c.createDataDisk(ctx, d.Value)
				if err != nil {
					return nil, err
				}
				created = d.Value
				defer func() {
					// Preflight failed before ctl could reference the new image.
					if created != "" {
						_ = os.Remove(created)
						_ = os.Remove(filepath.Dir(created))
					}
				}()
			}
			d.Value = filepath.Clean(d.Value)
			d.Format, err = c.dataDiskFormat(d.Value)
			if err != nil {
				return nil, err
			}
			release, err = c.lockDataDisks(ctx, vm, append(devices, d))
			if err != nil {
				return nil, err
			}
			defer release()
		default:
			return nil, errors.New(i18n.T(c.Locale, "devices.changed"))
		}
		args, err := ShellArgs(vm.ExtraArgs)
		if err != nil {
			return nil, err
		}
		next = JoinShellArgs(append(args, d.args()...))
	}
	// A failing child may already have saved vm.toml. Keep the image in
	// that case and give the user its location for recovery.
	image := created
	created = ""
	if err = c.Set(ctx, SetOpts{Name: vm.Name, ExtraArgs: &next}, io.Discard, io.Discard); err != nil {
		if image != "" {
			return nil, fmt.Errorf("%s (%s): %w", i18n.T(c.Locale, "devices.save"), image, err)
		}
		return nil, fmt.Errorf("%s: %w", i18n.T(c.Locale, "devices.save"), err)
	}
	return ExtraDevices(next)
}

func (c *Client) createDataDisk(ctx context.Context, size string) (string, error) {
	gb, ok := ParseSizeGB(size)
	if !ok || gb < 1 || gb > 65536 || !strings.HasSuffix(size, "G") {
		return "", errors.New(i18n.T(c.Locale, "devices.size"))
	}
	// Use an exclusive directory. Never ask qemu-img to truncate a user path.
	if err := os.MkdirAll(c.imagesDir, 0700); err != nil {
		return "", err
	}
	folder, err := os.MkdirTemp(c.imagesDir, "data-disk-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(folder, "data.qcow2")
	cmd := exec.CommandContext(ctx, c.qemuImgPath, "create", "-f", "qcow2", path, fmt.Sprintf("%.0fG", gb))
	host.HideConsole(cmd)
	cmd.Env = c.Env
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(path)
		_ = os.Remove(folder)
		return "", fmt.Errorf("qemu-img create: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return path, nil
}

func (c *Client) dataDiskFormat(path string) (string, error) {
	invalid := errors.New(i18n.T(c.Locale, "devices.image"))
	if !filepath.IsAbs(path) || IsWindowsRawDevicePath(path) || strings.ContainsAny(path, "\x00\r\n") ||
		strings.HasPrefix(filepath.ToSlash(path), "//") {
		return "", invalid
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".raw" && ext != ".img" && ext != ".qcow2" {
		return "", invalid
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() < 512 {
		return "", invalid
	}
	usage, err := host.InspectDiskUsage(path)
	if err != nil {
		return "", err
	}
	if usage.BackingBroken || usage.BackingDepth != 0 || (ext == ".qcow2" && usage.Format != "qcow2") {
		return "", invalid
	}
	return usage.Format, nil
}

// Recheck on launch, including hard-link aliases and disks serving as CoW
// parents. Hold the same cross-process locks as disk maintenance until start.
func (c *Client) PrepareDevices(ctx context.Context, vm VMDetail) (func(), error) {
	// Check before network/display preparation. Older show output can omit
	// the disk. LockLaunch checks the actual system disk again under lock.
	disk := vm.DiskPath()
	if c.listPhysicalDisks == nil && vm.Disk == "" && c.imagesDir != "" {
		var err error
		if disk, err = vmSystemDisk(vm.Directory); err != nil {
			return nil, err
		}
	}
	if err := c.checkDiskRuntime(disk); err != nil {
		return nil, err
	}
	if !strings.Contains(vm.ExtraArgs, "rgx-") {
		return func() {}, nil
	}
	devices, err := ExtraDevices(vm.ExtraArgs)
	if err != nil {
		return nil, err
	}
	if len(devices) > 0 {
		var models []string
		for _, d := range devices {
			if d.Kind == "nat" {
				models = append(models, "virtio-net-pci")
			} else {
				models = append(models, "nvme")
			}
		}
		if err := c.checkDeviceSupport(ctx, models...); err != nil {
			return nil, err
		}
	}
	return c.lockDataDisks(ctx, vm, devices)
}

func (c *Client) lockDataDisks(ctx context.Context, vm VMDetail, devices []ExtraDevice) (func(), error) {
	var paths []string
	for _, d := range devices {
		if d.Kind != "disk" {
			continue
		}
		if !filepath.IsAbs(d.Value) || IsWindowsRawDevicePath(d.Value) {
			return nil, errors.New(i18n.T(c.Locale, "devices.image"))
		}
		paths = append(paths, d.Value)
	}
	if len(paths) == 0 {
		return func() {}, nil
	}
	release, err := c.LockCoWDisks(ctx, paths...)
	if err != nil {
		return nil, err
	}
	if err := c.validateDataDisks(vm, devices); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (c *Client) validateDataDisks(vm VMDetail, devices []ExtraDevice) error {
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		return err
	}
	used := []string{vm.DiskPath(), vm.InstallerPath}
	args, err := ShellArgs(vm.ExtraArgs)
	if err != nil {
		return err
	}
	for i := 0; i+1 < len(args); i++ {
		if _, ok := extraDeviceAt(args[i:]); ok {
			i += 3
			continue
		}
		if args[i] == "-drive" {
			if path := qemuField(args[i+1], "file"); path != "" {
				used = append(used, path)
			}
		}
	}
	for _, other := range vms {
		used = append(used, c.registeredDisk(other))
		doc, err := ReadVMToml(other.Directory)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		used = append(used, doc.AuxiliaryFilePaths(other.Directory)...)
		if other.Name == vm.Name {
			continue
		}
		args, _ := doc.root["extra_args"].([]any)
		for _, arg := range args {
			if word, ok := arg.(string); ok {
				if path := qemuField(word, "file"); path != "" {
					used = append(used, path)
				}
			}
		}
	}
	for _, d := range devices {
		if d.Kind != "disk" {
			continue
		}
		format, err := c.dataDiskFormat(d.Value)
		if err != nil {
			return err
		}
		if format != d.Format {
			return errors.New(i18n.T(c.Locale, "devices.image"))
		}
		match := newDiskMatch(d.Value)
		if slices.ContainsFunc(used, match.matches) {
			return errors.New(i18n.T(c.Locale, "devices.duplicate"))
		}
		if err := c.checkCoWBackingUse(vms, "", match.matches); err != nil {
			return err
		}
		used = append(used, d.Value)
	}
	return nil
}
