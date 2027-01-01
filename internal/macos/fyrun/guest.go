package fyrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/pelletier/go-toml/v2"
)

type guest struct {
	cpus, memory         int
	disk, oc, code, vars string
	unlock               func()
	handles              []*os.File
}

func (g *guest) close() {
	for _, f := range g.handles {
		_ = f.Close()
	}
	g.unlock()
}

func localFile(name string) bool {
	return filepath.IsLocal(name) && filepath.Base(name) == name && name != "." && !strings.ContainsAny(name, ",:/\\") && strings.TrimRight(name, ". ") == name
}

func openGuest(cfg *config.Config, name string) (*guest, error) {
	if !localFile(name) {
		return nil, errors.New("expected a local VM name")
	}
	dir, err := filepath.Abs(filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms", name))
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(real, dir) || driver.ReadOwnerDriver(dir) != driver.BuiltinReimsMacOSDriverID {
		return nil, errors.New("expected a local macOS VM directory")
	}
	unlock, err := reims.LockVMDirectory(dir)
	if err != nil {
		return nil, err
	}
	g := &guest{unlock: unlock}
	if err = g.load(dir, name); err != nil {
		g.close()
		return nil, err
	}
	return g, nil
}

type guestConfig struct {
	Name, Profile, Disk string
	CPUs                int
	Memory              int    `toml:"memory_mib"`
	DiskFormat          string `toml:"disk_format"`
	Q35                 struct {
		OpenCore   string
		Format     string `toml:"opencore_format"`
		Code       string `toml:"firmware_code"`
		Vars       string `toml:"firmware_vars"`
		Controller string `toml:"disk_controller"`
		Installer  string
	}
}

func readGuestConfig(dir, name string) (guestConfig, error) {
	var vm guestConfig
	raw, err := os.ReadFile(filepath.Join(dir, "vm.toml"))
	if err != nil {
		return vm, err
	}
	if err = toml.Unmarshal(raw, &vm); err != nil {
		return vm, err
	}
	q := vm.Q35
	if vm.Name != name || vm.Profile != "q35-x86_64" || vm.DiskFormat != "qcow2" || q.Format != "qcow2" || q.Controller != "nvme" || q.Installer != "" {
		return vm, errors.New("FyRun macOS requires an installed Q35 x86_64 NVMe VM with standalone QCOW2 system and OpenCore disks")
	}
	if vm.CPUs < 1 || vm.CPUs > 64 || vm.Memory < 1024 {
		return vm, errors.New("invalid Q35 CPU or memory setting")
	}
	return vm, nil
}

func (g *guest) load(dir, name string) error {
	if _, err := os.Lstat(filepath.Join(dir, "qemu.pid")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot verify that QEMU is stopped (qemu.pid)")
	}
	suspended, err := reims.InspectSuspendState(dir)
	if err != nil {
		return err
	}
	if suspended {
		return errors.New("cannot probe a suspended VM")
	}
	vm, err := readGuestConfig(dir, name)
	if err != nil {
		return err
	}
	q := vm.Q35
	g.cpus, g.memory = vm.CPUs, vm.Memory
	for _, item := range []struct {
		name string
		dst  *string
	}{{vm.Disk, &g.disk}, {q.OpenCore, &g.oc}, {q.Code, &g.code}, {q.Vars, &g.vars}} {
		if !localFile(item.name) {
			return fmt.Errorf("expected a direct child of the VM directory: %q", item.name)
		}
		path := filepath.Join(dir, item.name)
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() || st.Size() == 0 {
			return fmt.Errorf("expected regular media: %s", path)
		}
		f, err := holdReadOnly(path)
		if err != nil {
			return fmt.Errorf("cannot hold %s read-only: %w", path, err)
		}
		g.handles = append(g.handles, f)
		*item.dst = path
	}
	return nil
}

func (g *guest) prepareDisks(ctx context.Context, exe, root, work string, verbose bool) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	img := ImgClient{Exe: exe}
	for _, disk := range []struct{ base, file string }{{g.disk, "disk.qcow2"}, {g.oc, "opencore.qcow2"}} {
		if linked, err := reims.HasQCOW2BackingFile(disk.base); err != nil {
			return err
		} else if linked {
			return errors.New("linked source disks are not supported")
		}
		meta, err := img.Info(ctx, disk.base)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", disk.base, err)
		}
		if meta.Format != "qcow2" || meta.BackingFile != nil || meta.VirtualSize == 0 || meta.VirtualSize%512 != 0 {
			return fmt.Errorf("expected standalone QCOW2 media: %s", disk.base)
		}
		if verbose && disk.file == "opencore.qcow2" {
			if err := prepareDiagnosticOC(g.oc, filepath.Join(work, disk.file)); err != nil {
				return err
			}
			continue
		}
		if err := img.Create(ctx, ImgCreateOptions{
			Path:        filepath.Join(work, disk.file),
			Size:        strconv.FormatUint(meta.VirtualSize, 10),
			Backing:     disk.base,
			BackingRoot: root,
		}); err != nil {
			return fmt.Errorf("create %s overlay: %w", disk.file, err)
		}
	}
	vars, err := os.ReadFile(g.vars)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(work, "vars.fd"), vars, 0600)
}

func prepareDiagnosticOC(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return opencore.EnableBootDiagnostics(dest)
}
