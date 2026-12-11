package datamigrate

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

var (
	ErrOverlappingRoots  = errors.New("the data folders overlap")
	ErrTargetNotEmpty    = errors.New("the destination data folder is not empty")
	ErrSparseUnsupported = errors.New("the destination does not support sparse files")
)

// Relocate copies the managed files before activate publishes the new location.
// The caller holds the migration lock through cleanup. A true result means the
// new folder is active even if some originals could not be removed.
func Relocate(source, target string, activate func() error, progress func(done, total int64), extraRoots ...string) (switched bool, err error) {
	src, dst, err := openMigrationFolders(source, target)
	if err != nil {
		return false, err
	}
	defer src.Close()
	defer dst.Close()
	roots := []string{"reims-go.json", rt.MultiKindStateFile, StampFile, "runtimes", "config", "data", "cache", "images", "shared", "downloads", "plugins", "reports", "logs", applevz.VMRoot}
	for _, path := range extraRoots {
		if !filepath.IsLocal(path) || filepath.Clean(path) == "." {
			return false, fmt.Errorf("invalid VM root %q", path)
		}
		roots = append(roots, migrationPathKey(filepath.ToSlash(filepath.Clean(path))))
	}
	files, err := migrationFiles(src, roots)
	if err != nil {
		return false, err
	}
	wiped, err := finishPendingProvisionWipes(src, source, files)
	if err != nil {
		return false, err
	}
	if wiped {
		files, err = migrationFiles(src, roots)
		if err != nil {
			return false, err
		}
	}
	stage := ".reims-move-" + rand.Text()
	if err := dst.Mkdir(stage, 0o700); err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, dst.RemoveAll(stage)) }()
	var total, done int64
	for _, f := range files {
		if f.info.Mode().IsRegular() {
			total += 3 * f.info.Size() // copy, verify destination, verify original
		}
	}
	advance := func(n int64) {
		done += n
		if progress != nil {
			progress(done, total)
		}
	}
	advance(0)
	if err := copyMigration(src, dst, stage, files, advance); err != nil {
		return false, err
	}
	current, err := migrationFiles(src, roots)
	if err != nil {
		return false, err
	}
	if !slices.EqualFunc(current, files, sameMigrationFile) {
		return false, errors.New("source data changed during migration")
	}
	if err := emptyDestination(dst, stage); err != nil {
		return false, err
	}
	if err := publishMigration(dst, stage, activate); err != nil {
		return false, err
	}
	return true, cleanMigration(src, dst, files, advance)
}

func finishPendingProvisionWipes(src *os.Root, source string, files []migrationFile) (bool, error) {
	dirInfos := map[string]fs.FileInfo{}
	dirs := map[string]struct{}{}
	for _, f := range files {
		if f.info.IsDir() {
			dirInfos[f.name] = f.info
			continue
		}
		base := path.Base(f.name)
		if base == ".reims-go-provision-wipe" || strings.HasPrefix(base, ".reims-go-provision-wiping-") {
			dirs[path.Dir(f.name)] = struct{}{}
		}
	}
	if len(dirs) == 0 {
		return false, nil
	}
	ordered := make([]string, 0, len(dirs))
	for d := range dirs {
		ordered = append(ordered, d)
	}
	slices.Sort(ordered)
	anyWiped := false
	for _, dirRel := range ordered {
		vmRoot := src
		closeRoot := false
		if dirRel != "." {
			var err error
			vmRoot, err = src.OpenRoot(dirRel)
			if err != nil {
				return false, fmt.Errorf("open source directory %s for provisioning wipe: %w", dirRel, err)
			}
			closeRoot = true
		}
		if invInfo, ok := dirInfos[dirRel]; ok {
			dirFile, derr := vmRoot.Open(".")
			if derr != nil {
				if closeRoot {
					_ = vmRoot.Close()
				}
				return false, fmt.Errorf("inspect source directory %s for provisioning wipe: %w", dirRel, derr)
			}
			curInfo, serr := dirFile.Stat()
			_ = dirFile.Close()
			if serr != nil || !sameMigrationInfo(invInfo, curInfo) {
				if closeRoot {
					_ = vmRoot.Close()
				}
				return false, fmt.Errorf("source directory changed before provisioning wipe: %s", dirRel)
			}
		}
		didWipe, err := installer.FinishPendingProvisionWipeInRoot(vmRoot, filepath.Join(source, filepath.FromSlash(dirRel)))
		if closeRoot {
			_ = vmRoot.Close()
		}
		if err != nil {
			return false, fmt.Errorf("finish pending provisioning wipe in %s: %w", dirRel, err)
		}
		if didWipe {
			anyWiped = true
		}
	}
	return anyWiped, nil
}

// LockFolders excludes commands using either explicit data root while the
// caller checks the VM inventory, copies files and cleans the original.
func LockFolders(source, target string, busy error) (func(), error) {
	src, dst, err := openMigrationFolders(source, target)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	defer dst.Close()
	releaseSrc, err := config.LockDataFolder(src, true, busy)
	if err != nil {
		return nil, err
	}
	releaseDst, err := config.LockDataFolder(dst, true, busy)
	if err != nil {
		releaseSrc()
		return nil, err
	}
	return func() {
		releaseDst()
		releaseSrc()
	}, nil
}

func openMigrationFolders(source, target string) (*os.Root, *os.Root, error) {
	src, err := os.OpenRoot(source)
	if err != nil {
		return nil, nil, err
	}
	dst, err := os.OpenRoot(target)
	if err != nil {
		src.Close()
		return nil, nil, err
	}
	if err = independentRoots(src, dst); err == nil {
		err = emptyDestination(dst, "")
	}
	if err != nil {
		src.Close()
		dst.Close()
		return nil, nil, err
	}
	return src, dst, nil
}

func independentRoots(src, dst *os.Root) error {
	for _, pair := range [][2]*os.Root{{src, dst}, {dst, src}} {
		ancestor, err := pair[0].Stat(".")
		if err != nil {
			return err
		}
		path, err := filepath.EvalSymlinks(pair[1].Name())
		if err != nil {
			return err
		}
		for {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			if os.SameFile(ancestor, info) {
				return ErrOverlappingRoots
			}
			parent := filepath.Dir(path)
			if path == parent {
				break
			}
			path = parent
		}
	}
	return nil
}

func migrationPathKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(name)
	}
	return name
}

func runtimeLock(name string) bool {
	return name == "runtimes/.reims-go-runtime.lock" || name == "runtimes/.reims-go-selection.lock"
}

func emptyDestination(dst *os.Root, stage string) error {
	return fs.WalkDir(dst.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		name = migrationPathKey(name)
		switch {
		case err != nil:
			return err
		case name == migrationPathKey(stage) && entry.IsDir():
			return fs.SkipDir
		case name == ".", name == "runtimes" && entry.IsDir():
			return nil
		case (name == config.DataRootLockFile || runtimeLock(name)) && entry.Type().IsRegular():
			return nil
		default:
			return fmt.Errorf("%w: %s", ErrTargetNotEmpty, name)
		}
	})
}

type migrationFile struct {
	name   string
	info   fs.FileInfo
	owned  bool
	link   string
	xattrs map[string]string
	hash   [sha256.Size]byte
}

func migrationFiles(src *os.Root, roots []string) ([]migrationFile, error) {
	var files []migrationFile
	err := fs.WalkDir(src.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		key := migrationPathKey(name)
		if err != nil || name == "." || runtimeLock(key) {
			return err
		}
		owned, ancestor := false, false
		for _, root := range roots {
			owned = owned || key == root || strings.HasPrefix(key, root+"/")
			ancestor = ancestor || strings.HasPrefix(root, key+"/")
		}
		if !owned && !ancestor {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := src.Lstat(name)
		if err != nil {
			return err
		}
		file := migrationFile{name: name, info: info, owned: owned}
		switch {
		case info.IsDir(), info.Mode().IsRegular():
		case info.Mode()&os.ModeSymlink != 0:
			file.link, err = src.Readlink(name)
			if err != nil {
				return err
			}
			// Root.Stat resolves the entire chain and rejects external targets.
			if _, err := src.Stat(name); err != nil {
				return err
			}
		case info.Mode()&os.ModeSocket != 0:
			return nil // Local control sockets belong to their running process.
		default:
			return fmt.Errorf("cannot migrate special file %s", name)
		}
		if err := readMigrationMetadata(src, &file); err != nil {
			return err
		}
		files = append(files, file)
		return nil
	})
	return files, err
}

func sameMigrationFile(a, b migrationFile) bool {
	return a.name == b.name && a.link == b.link && sameMigrationInfo(a.info, b.info) && maps.Equal(a.xattrs, b.xattrs)
}

func sameMigrationInfo(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && a.Mode() == b.Mode() && (a.IsDir() || a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()))
}

// Only names published by this transaction are rolled back. The caller may
// have rebuilt indexes or boot media in those directories before activation.
func publishMigration(dst *os.Root, stage string, activate func() error) (err error) {
	var published []string
	defer func() {
		if err != nil {
			for _, name := range slices.Backward(published) {
				err = errors.Join(err, dst.RemoveAll(name))
			}
		}
	}()
	entries, err := fs.ReadDir(dst.FS(), stage)
	if err != nil {
		return err
	}
	publish := func(name string) error {
		if _, err := dst.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrTargetNotEmpty, name)
		}
		if err := dst.Rename(filepath.Join(stage, name), name); err != nil {
			return err
		}
		published = append(published, name)
		return nil
	}
	for _, entry := range entries {
		name := entry.Name()
		if info, statErr := dst.Lstat(name); migrationPathKey(name) == "runtimes" && statErr == nil && info.IsDir() {
			children, err := fs.ReadDir(dst.FS(), stage+"/"+name)
			if err != nil {
				return err
			}
			for _, child := range children {
				if err := publish(filepath.Join(name, child.Name())); err != nil {
					return err
				}
			}
		} else if err := publish(name); err != nil {
			return err
		}
	}
	return activate()
}
