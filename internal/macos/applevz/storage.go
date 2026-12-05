package applevz

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
)

const (
	configFile       = "config.json"
	runnerLock       = ".applevz.lock"
	statusFile       = ".applevz-status.json"
	machineDirectory = "machine"
	logFile          = "runner.log"
)

type instance struct{ dir, name string }

type runnerStatus struct {
	State string `json:"state"`
	PID   int    `json:"pid"`
}

func (vm instance) path(parts ...string) string {
	return filepath.Join(append([]string{vm.dir}, parts...)...)
}

func (d *Driver) root(create bool) (string, error) {
	if d.opts.DataRoot == nil {
		return "", errors.New("Apple virtualization has no configured data folder")
	}
	data := d.opts.DataRoot()
	if !filepath.IsAbs(data) {
		return "", errors.New("Apple virtualization needs an absolute data folder")
	}
	if create {
		if err := os.MkdirAll(data, 0o700); err != nil {
			return "", err
		}
	}
	data, err := filepath.EvalSymlinks(data)
	if err != nil {
		return "", err
	}
	root := filepath.Join(data, VMRoot)
	if create {
		if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return root, requireDirectory(root)
}

func requireDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("not a plain directory: %s", path)
	}
	return nil
}

// Operations addressing an existing instance match names independently of the
// filesystem's case sensitivity. New names may not collide under that rule.
func namedInstance(root, name string) (instance, error) {
	if !validName(name) {
		return instance{}, fmt.Errorf("invalid Apple VM name %q", name)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return instance{}, err
	}
	var actual string
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), name) {
			if actual != "" {
				return instance{}, fmt.Errorf("multiple directory entries match VM %q", name)
			}
			actual = entry.Name()
		}
	}
	if actual == "" {
		return instance{}, fmt.Errorf("Apple VM %q: %w", name, os.ErrNotExist)
	}
	return instance{dir: filepath.Join(root, actual), name: actual}, nil
}

func (d *Driver) find(name string) (instance, error) {
	root, err := d.root(false)
	if err != nil {
		return instance{}, err
	}
	return ownedInstance(root, name)
}

func ownedInstance(root, name string) (instance, error) {
	vm, err := namedInstance(root, name)
	if err != nil {
		return instance{}, err
	}
	if err := requireDirectory(vm.dir); err != nil {
		return instance{}, err
	}
	if !vm.owned() {
		return instance{}, fmt.Errorf("Apple VM %q is not registered: %w", name, os.ErrNotExist)
	}
	return vm, nil
}

func (vm instance) owned() bool {
	b, err := readSmallFile(vm.path(driver.OwnerMarkerFile))
	return err == nil && strings.TrimSpace(string(b)) == ID
}

func (vm instance) config() (vmConfig, error) {
	var cfg vmConfig
	b, err := readSmallFile(vm.path(configFile))
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("read VM configuration: %w", err)
	}
	if cfg.Name != vm.name || cfg.CPUs < minCPUs || cfg.CPUs > maxCPUs || cfg.MemoryMiB < minMemoryMiB ||
		cfg.MemoryMiB > maxMemoryMiB || cfg.DiskGiB < minDiskGiB || cfg.DiskGiB > maxDiskGiB {
		return cfg, errors.New("invalid VM configuration")
	}
	return cfg, nil
}

func (vm instance) installed() error {
	if err := requireDirectory(vm.path(machineDirectory)); err != nil {
		return fmt.Errorf("Apple VM is not installed: %w", err)
	}
	for _, artifact := range []string{"hardware-model", "machine-id", "auxiliary-storage", "disk.img"} {
		info, err := os.Lstat(vm.path(machineDirectory, artifact))
		if err != nil {
			return fmt.Errorf("missing VM installation artifact %s: %w", artifact, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 || sharedFile(info) {
			return fmt.Errorf("invalid VM installation artifact %s", artifact)
		}
	}
	return nil
}

func (vm instance) status() (runnerStatus, error) {
	path := vm.path(runnerLock)
	file, err := openRegular(path, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return runnerStatus{State: "stopped"}, nil
	}
	if err != nil {
		return runnerStatus{}, err
	}
	defer file.Close()
	idle, err := tryStatusLock(file)
	if err != nil {
		return runnerStatus{}, err
	}
	if err := validateOpened(path, file); err != nil {
		return runnerStatus{}, err
	}
	if idle {
		return runnerStatus{State: "stopped"}, nil
	}
	return vm.activeStatus()
}

func (vm instance) activeStatus() (runnerStatus, error) {
	b, err := readSmallFile(vm.path(statusFile))
	if errors.Is(err, os.ErrNotExist) {
		return runnerStatus{State: "starting"}, nil
	}
	if err != nil {
		return runnerStatus{}, err
	}
	var status runnerStatus
	if err := json.Unmarshal(b, &status); err != nil {
		return runnerStatus{}, fmt.Errorf("read runner status: %w", err)
	}
	switch status.State {
	case "installing", "starting", "running", "stopping":
		if status.PID > 0 {
			return status, nil
		}
	}
	return runnerStatus{}, errors.New("invalid runner status")
}

func lockOperations(root, name string) (*os.File, error) {
	if !validName(name) {
		return nil, fmt.Errorf("invalid Apple VM name %q", name)
	}
	dir := filepath.Join(root, ".operations")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := requireDirectory(dir); err != nil {
		return nil, err
	}
	lock, err := acquireLock(filepath.Join(dir, strings.ToLower(name)), true)
	if err == nil && lock == nil {
		err = fmt.Errorf("another operation is in progress for VM %q", name)
	}
	return lock, err
}

func acquireLock(path string, create bool) (*os.File, error) {
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	file, err := openRegular(path, flags)
	if err != nil {
		return nil, err
	}
	locked, err := filelock.TryLock(file)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if err := validateOpened(path, file); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !locked {
		return nil, file.Close()
	}
	return file, nil
}

func openRegular(path string, flags int) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || sharedFile(info)) {
		return nil, fmt.Errorf("not a plain file: %s", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	f, err := openFile(path, flags)
	if err != nil {
		return nil, err
	}
	if err := validateOpened(path, f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func openFile(path string, flags int) (*os.File, error) {
	if runtime.GOOS != "windows" || filepath.Base(path) != runnerLock {
		return os.OpenFile(path, flags|safeOpenFlags, 0o600)
	}
	// Windows requires delete sharing to unlink the held runtime lock during
	// Delete. Root.OpenFile enables it without releasing the owner's lock.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenFile(runnerLock, flags, 0o600)
}

func validateOpened(path string, f *os.File) error {
	fromFile, err := f.Stat()
	if err != nil {
		return err
	}
	fromPath, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fromPath.Mode().IsRegular() || sharedFile(fromPath) || !os.SameFile(fromFile, fromPath) {
		return fmt.Errorf("not a plain file: %s", path)
	}
	return nil
}

func readSmallFile(path string) ([]byte, error) {
	f, err := openRegular(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 64 << 10
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(b) > limit {
		return nil, fmt.Errorf("metadata file exceeds %d bytes: %s", limit, filepath.Base(path))
	}
	return b, err
}

func (vm instance) logTail(limit int64) (string, error) {
	f, err := openRegular(vm.path(logFile), os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if _, err := f.Seek(max(info.Size()-limit, 0), io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	return string(data), err
}
