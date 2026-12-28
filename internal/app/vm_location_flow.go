package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// GetVMsDir returns the effective VM directory root and the raw configured
// override ("" means the managed default inside DataRoot).
func (a *App) GetVMsDir() (root string, custom string, err error) {
	cfg := a.runtimeConfig()
	return cfg.VMsRoot(), strings.TrimSpace(cfg.VMsDir), nil
}

// SetVMsDir changes where new VMs are created. When migrateExisting is true,
// every currently registered VM directory is moved into the new root first so
// the whole system follows the new location. Existing VMs are never moved
// while they are running.
func (a *App) SetVMsDir(dir string, migrateExisting bool) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	dir = strings.TrimSpace(config.ExpandHomePath(dir))
	if dir != "" {
		if err := validateVMsDir(dir); err != nil {
			return err
		}
	}
	cfg := a.runtimeConfig()
	oldRoot := cfg.VMsRoot()
	newRoot := dir
	if newRoot == "" {
		newRoot = cfg.DefaultVMsDir()
	}
	if !migrateExisting || sameVMPath(oldRoot, newRoot) {
		return a.setPreference(func(c *config.Config) { c.VMsDir = dir })
	}
	registered, err := reims.ListRegisteredVMs(cfg.DataRoot)
	if err != nil {
		return err
	}
	plan, err := a.planVMsDirMigration(cfg, registered, newRoot)
	if err != nil {
		return err
	}
	for _, m := range plan {
		if err := moveVMDirectoryFiles(cfg.DataRoot, m.name, m.from, m.to); err != nil {
			return err
		}
	}
	return a.setPreference(func(c *config.Config) { c.VMsDir = dir })
}

// MoveVMDirectory relocates a single VM to destRoot (or to the configured
// VMsRoot when destRoot is empty) and updates the registry so reims-ctl and
// every GUI list find it at the new path.
func (a *App) MoveVMDirectory(name, destRoot string) error {
	if err := a.requireWritableDataRoot(); err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if !windowsVMNameRe.MatchString(name) {
		return fmt.Errorf("虚拟机名称不合法: %s", name)
	}
	cfg := a.runtimeConfig()
	vmDir := findLinuxVMDir(cfg, name)
	if vmDir == "" {
		if registered, err := reims.ListRegisteredVMs(cfg.DataRoot); err == nil {
			for _, vm := range registered {
				if strings.EqualFold(vm.Name, name) && vm.Directory != "" {
					if _, serr := os.Stat(vm.Directory); serr == nil {
						vmDir = vm.Directory
						break
					}
				}
			}
		}
	}
	if vmDir == "" {
		return fmt.Errorf("找不到虚拟机: %s", name)
	}
	destRoot = strings.TrimSpace(config.ExpandHomePath(destRoot))
	if destRoot == "" {
		destRoot = cfg.VMsRoot()
	} else if err := validateVMsDir(destRoot); err != nil {
		return err
	}
	dest := vmDirInRoot(destRoot, vmDir, name)
	if sameVMPath(vmDir, dest) {
		return nil
	}
	plan, err := a.planVMsDirMigration(cfg, []driver.VMInfo{{Name: name, Directory: vmDir}}, destRoot)
	if err != nil {
		return err
	}
	return moveVMDirectoryFiles(cfg.DataRoot, plan[0].name, plan[0].from, plan[0].to)
}

type vmDirMove struct {
	name string
	from string
	to   string
}

// planVMsDirMigration validates preconditions for every VM before any files
// are touched: no running VM, no conflicting target, no nested directories.
func (a *App) planVMsDirMigration(cfg config.Config, vms []driver.VMInfo, destRoot string) ([]vmDirMove, error) {
	loc := i18n.EffectiveLocale(cfg.Locale)
	if err := a.checkDataRootSwitch(loc); err != nil {
		return nil, err
	}
	if err := validateVMsDir(destRoot); err != nil {
		return nil, err
	}
	dataRoot := filepath.Clean(cfg.DataRoot)
	if pathsNested(destRoot, dataRoot) || pathsNested(dataRoot, destRoot) {
		return nil, errors.New("虚拟机位置不能与数据目录相互嵌套")
	}
	var plan []vmDirMove
	for _, vm := range vms {
		from := filepath.Clean(vm.Directory)
		if from == "" || !pathExists(from) {
			continue
		}
		to := vmDirInRoot(destRoot, from, vm.Name)
		if sameVMPath(from, to) {
			continue
		}
		if pathsNested(to, from) || pathsNested(from, to) {
			return nil, fmt.Errorf("虚拟机 %s 的目标路径与源路径嵌套", vm.Name)
		}
		if pathExists(to) {
			return nil, fmt.Errorf("目标目录已存在: %s", to)
		}
		plan = append(plan, vmDirMove{name: vm.Name, from: from, to: to})
	}
	return plan, nil
}

// moveVMDirectoryFiles moves one VM directory, updates vms.toml, and rolls
// back on failure. Callers must have verified the VM is stopped.
func moveVMDirectoryFiles(dataRoot, name, from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	copied := false
	if err := os.Rename(from, to); err != nil {
		// Cross-volume rename fails with EXDEV; fall back to copy + delete.
		if !isCrossDevice(err) {
			return fmt.Errorf("移动虚拟机 %s 失败: %w", name, err)
		}
		if err := copyDirTree(from, to); err != nil {
			_ = os.RemoveAll(to)
			return fmt.Errorf("跨盘移动虚拟机 %s 失败: %w", name, err)
		}
		copied = true
		if err := os.RemoveAll(from); err != nil {
			_ = os.RemoveAll(to)
			return fmt.Errorf("清理虚拟机 %s 原目录失败: %w", name, err)
		}
	}
	if err := reims.UpdateVMRegistrationDir(dataRoot, name, to); err != nil {
		// Best-effort rollback to keep the registry pointing at a real dir.
		if !copied {
			_ = os.Rename(to, from)
		} else {
			_ = copyDirTree(to, from)
			_ = os.RemoveAll(to)
		}
		_ = reims.UpdateVMRegistrationDir(dataRoot, name, from)
		return fmt.Errorf("更新虚拟机 %s 注册信息失败: %w", name, err)
	}
	return nil
}

func isCrossDevice(err error) bool {
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return errors.Is(linkErr.Err, syscall.EXDEV)
	}
	return false
}

func copyDirTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if info.Mode()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func validateVMsDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("虚拟机目录请使用绝对路径: %s", dir)
	}
	clean := filepath.Clean(dir)
	if clean == string(filepath.Separator) || clean == filepath.Dir(clean) {
		return errors.New("不能把虚拟机目录设为磁盘根目录")
	}
	st, err := os.Stat(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("目标目录不存在: %s", clean)
		}
		return fmt.Errorf("无法访问目标目录: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("目标位置不是目录: %s", clean)
	}
	probe := filepath.Join(clean, ".reims-go-write-probe")
	if err := os.WriteFile(probe, []byte{}, 0o600); err != nil {
		return fmt.Errorf("目标目录不可写: %w", err)
	}
	_ = os.Remove(probe)
	return nil
}

func sameVMPath(a, b string) bool {
	aa, bb := filepath.Clean(a), filepath.Clean(b)
	if goruntime.GOOS == "windows" {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

// vmDirInRoot preserves family sub-directories (ios/, windows/) when moving a
// VM into a new root, so migrating never mixes guest namespaces.
func vmDirInRoot(root, currentDir, name string) string {
	parent := filepath.Base(filepath.Dir(currentDir))
	if parent == "ios" || parent == "windows" {
		return filepath.Join(root, parent, name)
	}
	return filepath.Join(root, name)
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func pathsNested(child, parent string) bool {
	rel, err := filepath.Rel(filepath.Clean(parent), filepath.Clean(child))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
