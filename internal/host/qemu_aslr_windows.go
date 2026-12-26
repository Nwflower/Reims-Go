package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	qemuImage      = "qemu-system-x86_64.exe"
	qemuIFEO       = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Image File Execution Options\` + qemuImage
	aslrOriginal   = "ReimsGoASLROriginal"
	filterMode     = "ReimsGoASLRFilterMode"
	createdFilter  = 1 << 8
	createdOptions = 1 << 9
)

// SyncQEMUASLR reconciles this runtime directory's owned mitigations. An empty
// target removes them. No elevation is needed when the rules already match.
func SyncQEMUASLR(ctx context.Context, runtimesDir, qemuPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := ApplyQEMUASLR(runtimesDir, qemuPath)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) || windows.GetCurrentProcessToken().IsElevated() {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := windows.ComposeCommandLine([]string{QEMUASLRHelperArg, runtimesDir, qemuPath})
	// Once authorized, wait for the helper to finish before the caller commits
	// or rolls back the corresponding runtime preference.
	code, err := runElevatedWait(context.WithoutCancel(ctx), exe, args)
	if err != nil {
		return err
	}
	switch code {
	case 0:
		return nil
	case QEMUASLRImagePolicyExitCode:
		return ErrQEMUASLRImagePolicy
	default:
		return fmt.Errorf("apply QEMU ASLR: helper exited with code %d", code)
	}
}

func ApplyQEMUASLR(runtimesDir, qemuPath string) error {
	// Separate data directories can share the image key and its UseFilter value.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	name := windows.StringToUTF16Ptr(`Global\Reims-Go-QEMU-ASLR`)
	mutex, err := windows.CreateMutex(nil, false, name)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return err
	}
	defer windows.CloseHandle(mutex)
	event, err := windows.WaitForSingleObject(mutex, 5000)
	if err != nil {
		return err
	}
	if event != windows.WAIT_OBJECT_0 && event != windows.WAIT_ABANDONED {
		return errors.New("timed out waiting for the QEMU policy update")
	}
	defer windows.ReleaseMutex(mutex)
	return reconcileQEMUASLR(registry.LOCAL_MACHINE, qemuIFEO, runtimesDir, qemuPath, windows.GetCurrentProcessToken().IsElevated())
}

var bundledQEMUDir atomic.Pointer[func(string) bool]

// RegisterBundledQEMUDir installs the runtime's bundled layout check once at
// startup. Without it only ordinary runtime directories are accepted.
func RegisterBundledQEMUDir(check func(string) bool) {
	if check == nil || !bundledQEMUDir.CompareAndSwap(nil, &check) {
		panic("invalid or duplicate QEMU directory validator")
	}
}

func runtimeQEMUPath(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	parts := strings.Split(rel, `\`)
	if len(parts) < 4 || !strings.EqualFold(filepath.Join(parts[len(parts)-3:]...), filepath.Join("qemu", "bin", qemuImage)) {
		return false
	}
	if len(parts) <= 5 {
		return true
	}
	check := bundledQEMUDir.Load()
	return check != nil && (*check)(filepath.Join(parts[:len(parts)-3]...))
}

// Without elevation the same checks run read-only, even if a custom ACL would
// allow writing some of the keys. Declining UAC must leave every key untouched.
func reconcileQEMUASLR(hive registry.Key, imagePath, root, target string, canWrite bool) error {
	if !filepath.IsAbs(root) || !strings.EqualFold(filepath.Base(root), "runtimes") ||
		(target != "" && (!filepath.IsAbs(target) || filepath.Clean(target) != target || !runtimeQEMUPath(root, target))) {
		return fmt.Errorf("invalid QEMU ASLR runtime path %q in %q", target, root)
	}
	image, err := registry.OpenKey(hive, imagePath, registry.READ)
	var createdImage bool
	if errors.Is(err, registry.ErrNotExist) {
		if target == "" {
			return nil
		}
		if !canWrite {
			return windows.ERROR_ACCESS_DENIED
		}
		var existed bool
		image, existed, err = registry.CreateKey(hive, imagePath, registry.READ|registry.WRITE)
		createdImage = !existed
	}
	if err != nil {
		return err
	}
	defer image.Close()
	names, err := image.ReadSubKeyNames(-1)
	if err != nil {
		return err
	}
	var active string
	var stale []string
	otherOwner := false
	filters := len(names)
	for _, name := range names {
		path, owned, err := readASLRFilter(image, name)
		if aslrKeyGone(err) {
			filters--
			continue
		}
		if err != nil {
			return err
		}
		if !runtimeQEMUPath(root, path) {
			otherOwner = otherOwner || owned
			continue
		}
		if strings.EqualFold(path, target) {
			if active != "" {
				return fmt.Errorf("multiple QEMU policy filters for %q", path)
			}
			active = name
		} else if owned {
			stale = append(stale, name)
		}
	}
	if target != "" {
		if err := enableASLRPathFilters(image, createdImage, active == "", filters, canWrite); err != nil {
			return err
		}
		if active == "" {
			active = fmt.Sprintf("Reims-Go-%x", sha256.Sum256([]byte(strings.ToLower(target))))
		}
		if err := updateASLRFilter(image, active, target, canWrite); err != nil {
			return err
		}
	}
	for _, name := range stale {
		if err := updateASLRFilter(image, name, "", canWrite); err != nil && !aslrKeyGone(err) {
			return err
		}
	}
	if target != "" || otherOwner {
		return nil
	}
	return restoreASLRFilterMode(hive, imagePath, image, canWrite)
}

// A different policy editor can remove a filter after it was enumerated.
func aslrKeyGone(err error) bool {
	return errors.Is(err, registry.ErrNotExist) || errors.Is(err, windows.ERROR_KEY_DELETED)
}

func readASLRFilter(image registry.Key, name string) (path string, owned bool, err error) {
	k, err := registry.OpenKey(image, name, registry.QUERY_VALUE)
	if err != nil {
		return "", false, err
	}
	defer k.Close()
	path, _, err = k.GetStringValue("FilterFullPath")
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil // An existing subkey without a path still counts.
	}
	if err != nil {
		return "", false, err
	}
	_, _, err = k.GetIntegerValue(aslrOriginal)
	if errors.Is(err, registry.ErrNotExist) {
		return path, false, nil
	}
	return path, err == nil, err
}

func enableASLRPathFilters(image registry.Key, createdImage, newPath bool, filters int, canWrite bool) error {
	if newPath {
		values, err := image.ReadValueNames(-1)
		if err != nil {
			return err
		}
		for _, v := range values {
			if !strings.EqualFold(v, "UseFilter") && !strings.EqualFold(v, filterMode) {
				return fmt.Errorf("%w: %q", ErrQEMUASLRImagePolicy, v)
			}
		}
	}
	useFilter, _, err := image.GetIntegerValue("UseFilter")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	if useFilter == 1 {
		return nil
	}
	if filters != 0 || useFilter != 0 {
		return errors.New("QEMU has incompatible Windows path filter settings")
	}
	if !canWrite {
		return windows.ERROR_ACCESS_DENIED
	}
	// 1 = missing UseFilter, 2 = existing zero, 3 = newly created image.
	mode := uint32(1)
	if createdImage {
		mode = 3
	} else if err == nil {
		mode = 2
	}
	w, err := registry.OpenKey(image, "", registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer w.Close()
	if err := w.SetDWordValue(filterMode, mode); err != nil {
		return err
	}
	return w.SetDWordValue("UseFilter", 1)
}

func restoreASLRFilterMode(hive registry.Key, imagePath string, image registry.Key, canWrite bool) error {
	mode, _, err := image.GetIntegerValue(filterMode)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !canWrite {
		return windows.ERROR_ACCESS_DENIED
	}
	info, err := image.Stat()
	if err != nil {
		return err
	}
	useFilter, _, err := image.GetIntegerValue("UseFilter")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	w, err := registry.OpenKey(hive, imagePath, registry.READ|registry.WRITE)
	if err != nil {
		return err
	}
	defer w.Close()
	if useFilter == 1 && info.SubKeyCount == 0 {
		if mode == 3 && info.ValueCount == 2 {
			return registry.DeleteKey(hive, imagePath)
		}
		if mode == 2 {
			err = w.SetDWordValue("UseFilter", 0)
		} else {
			err = w.DeleteValue("UseFilter")
		}
		if err != nil {
			return err
		}
	}
	return w.DeleteValue(filterMode)
}

func updateASLRFilter(image registry.Key, name, target string, canWrite bool) error {
	k, err := registry.OpenKey(image, name, registry.READ)
	create := errors.Is(err, registry.ErrNotExist)
	if create && target != "" {
		if !canWrite {
			return windows.ERROR_ACCESS_DENIED
		}
		var existed bool
		k, existed, err = registry.CreateKey(image, name, registry.READ|registry.WRITE)
		create = !existed
	}
	if err != nil {
		return err
	}
	defer k.Close()
	if create {
		if err := k.SetStringValue("FilterFullPath", target); err != nil {
			return err
		}
	} else if target != "" {
		path, _, err := k.GetStringValue("FilterFullPath")
		if err != nil || !strings.EqualFold(path, target) {
			return fmt.Errorf("QEMU policy filter %q does not match %q", name, target)
		}
	}
	options, _, err := k.GetBinaryValue("MitigationOptions")
	newOptions := errors.Is(err, registry.ErrNotExist)
	if newOptions {
		options = make([]byte, 24)
	} else if err != nil {
		return err
	}
	if len(options) < 3 {
		return errors.New("invalid QEMU MitigationOptions length")
	}
	original, _, err := k.GetIntegerValue(aslrOriginal)
	owned := err == nil
	if !owned && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	// Windows PROCESS_CREATION_MITIGATION_POLICY_*_ASLR fields occupy bits
	// 16..17 (bottom-up) and 20..21 (high entropy); value 1 means always on.
	if target != "" && options[2]&0x33 == 0x11 {
		return nil
	}
	if !canWrite {
		return windows.ERROR_ACCESS_DENIED
	}
	w, err := registry.OpenKey(image, name, registry.READ|registry.WRITE)
	if err != nil {
		return err
	}
	defer w.Close()
	if target != "" {
		if !owned {
			original = uint64(options[2] & 0x33)
			if create {
				original |= createdFilter
			}
			if newOptions {
				original |= createdOptions
			}
			if err := w.SetDWordValue(aslrOriginal, uint32(original)); err != nil {
				return err
			}
		}
		options[2] = options[2]&^0x33 | 0x11
		return w.SetBinaryValue("MitigationOptions", options)
	}
	for _, shift := range []uint{0, 4} {
		mask := byte(3 << shift)
		if options[2]&mask == 1<<shift {
			options[2] = (options[2] &^ mask) | byte(original)&mask
		}
	}
	if original&createdOptions != 0 && len(bytes.Trim(options, "\x00")) == 0 {
		if err := w.DeleteValue("MitigationOptions"); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
	} else if err := w.SetBinaryValue("MitigationOptions", options); err != nil {
		return err
	}
	info, err := w.Stat()
	if err != nil {
		return err
	}
	if original&createdFilter != 0 && info.SubKeyCount == 0 && info.ValueCount == 2 {
		// Only our journal and FilterFullPath remain.
		return registry.DeleteKey(image, name)
	}
	return w.DeleteValue(aslrOriginal)
}
