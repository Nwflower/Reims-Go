//go:build windows

package selfupdate

import (
	"bytes"
	"context"
	"debug/pe"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/envutil"
	"github.com/Nwflower/reims-go/internal/executil"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/tray"
	"github.com/Nwflower/reims-go/internal/updatesupport"
	"github.com/Nwflower/reims-go/internal/version"
	"golang.org/x/sys/windows"
)

var ErrUpdateBlockedByNativeSession = corectl.ErrUpdateBlockedByNativeSession

// LockDesktopStartup serializes replacement and instance lock acquisition across
// launches. A dedicated OS thread owns the mutex until the window is ready.
func LockDesktopStartup(instanceID string) (func(), error) {
	ready := make(chan error, 1)
	released := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		h, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(instanceID+"-desktop-startup"))
		if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			ready <- err
			return
		}
		defer windows.CloseHandle(h)
		event, err := windows.WaitForSingleObject(h, 45_000)
		if err == nil && event != windows.WAIT_OBJECT_0 && event != windows.WAIT_ABANDONED {
			err = fmt.Errorf("could not acquire the Reims-Go startup mutex (%#x)", event)
		}
		ready <- err
		if err == nil {
			<-released
			_ = windows.ReleaseMutex(h)
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() {
		close(released)
		<-done
	}), nil
}

func discoverClient(legacyPID uint32) (*corectl.Client, uint32, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := corectl.Discover(ctx, corectl.DefaultInstanceID)
	if errors.Is(err, corectl.ErrNotRunning) {
		return nil, legacyPID, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return c, c.Info.PID, nil
}

// Takeover replaces the running client's executable at the exact path used by
// its shortcuts. The caller holds the desktop startup lock. The window PID is
// only a hint for clients predating Core discovery.
func Takeover(legacyPID uint32, relaunchArgs []string, windowPID func() uint32) (taken bool, err error) {
	// The compatibility probe runs the old client's version command. Never
	// launch that executable with elevated privileges inherited from this one.
	if updatesupport.DevBuild || windows.GetCurrentProcessToken().IsElevated() {
		return false, nil
	}
	core, pid, err := discoverClient(legacyPID)
	if err != nil {
		return false, err
	}
	if core != nil {
		defer core.Close()
	}
	if pid == 0 || pid == uint32(os.Getpid()) {
		return false, nil
	}
	access := uint32(windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.SYNCHRONIZE)
	if core == nil {
		access |= windows.PROCESS_QUERY_INFORMATION | windows.PROCESS_VM_READ
	}
	process, err := windows.OpenProcess(access, false, pid)
	if err != nil {
		if core == nil && !errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return false, fmt.Errorf("verify legacy desktop process: %w", err)
		}
		return false, nil
	}
	defer windows.CloseHandle(process)
	if !sameUser(process) {
		return false, nil
	}

	buf := make([]uint16, 32768)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(process, 0, &buf[0], &size); err != nil {
		return false, nil
	}
	target := windows.UTF16ToString(buf[:size])
	source, err := Executable()
	if err != nil {
		return false, err
	}
	oldFile, err := os.Stat(target)
	if err != nil || !oldFile.Mode().IsRegular() {
		return false, nil
	}
	if current, err := os.Stat(source); err != nil || os.SameFile(current, oldFile) {
		return false, err
	}
	oldBuild, err := readPEBuildInfo(target)
	newBuild, ok := debug.ReadBuildInfo()
	if err != nil || !ok || oldBuild.Path != newBuild.Path || oldBuild.Main.Path != newBuild.Main.Path {
		return false, nil
	}
	var oldVersion string
	if core != nil {
		var ct, exit, kernel, user windows.Filetime
		if err := windows.GetProcessTimes(process, &ct, &exit, &kernel, &user); err != nil {
			return false, err
		}
		if int64(ct.HighDateTime)<<32|int64(ct.LowDateTime) != core.Info.CreateTime100ns || !fileMatches(core.ExePath, oldFile) {
			return false, errors.New("Core process identity changed")
		}
		oldVersion = core.Info.AppVersion
	} else {
		oldVersion, err = probeVersion(target)
	}
	if err != nil || version.Compare(oldVersion, "") <= 0 || !isNewerClient(version.Version, newBuild, oldVersion, oldBuild) {
		return false, nil
	}
	guard, err := admitTakeover(core, process)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, guard.close()) }()

	// Stage the copy first so a read-only install folder leaves the old
	// client running. The unique name also avoids the in-app updater's .new.
	staged, err := stageExecutable(source, target, ".reims-go-takeover-*")
	if err != nil {
		return false, fmt.Errorf("stage update next to %s: %w", target, err)
	}
	defer os.Remove(staged)
	if !fileMatches(target, oldFile) {
		return false, nil
	}
	if err := requestExit(core, func() error { return closeClient(process, pid) }); err != nil {
		return false, fmt.Errorf("close old Reims-Go: %w", err)
	}
	if !fileMatches(target, oldFile) {
		return false, nil // the old client may have completed an in-app update
	}

	backup, err := stageExecutable(target, target, filepath.Base(target)+".old-*")
	if err != nil {
		return false, fmt.Errorf("back up %s: %w", target, err)
	}
	if !fileMatches(target, oldFile) {
		_ = os.Remove(backup)
		return false, nil
	}
	if err := guard.replace(staged, target); err != nil {
		_ = os.Remove(backup)
		return false, fmt.Errorf("replace %s: %w", target, err)
	}
	if exited, err := launchReplacement(target, relaunchArgs, windowPID); err != nil {
		if !exited {
			return false, fmt.Errorf("cannot confirm replacement startup (backup %s): %w", backup, err)
		}
		if restoreErr := guard.replace(backup, target); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("restore the old client from %s: %w", backup, restoreErr))
		}
		return false, fmt.Errorf("reopen %s: %w", target, err)
	}
	return true, nil
}

// The command line identifies the launch root only. SetDataRoot publishes
// a new location before switching, even when launched with an override.
func legacyDataRoot(process windows.Handle) (string, error) {
	const capacity = 65536 + unsafe.Sizeof(windows.NTUnicodeString{})
	buf := make([]byte, capacity)
	var n uint32
	if err := windows.NtQueryInformationProcess(process, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n); err != nil {
		return "", err
	}
	header := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
	offset := uintptr(unsafe.Pointer(header.Buffer)) - uintptr(unsafe.Pointer(&buf[0]))
	if n > uint32(len(buf)) || offset < unsafe.Sizeof(*header) || offset > uintptr(n) || offset%2 != 0 || header.Length%2 != 0 || uintptr(header.Length) > uintptr(n)-offset {
		return "", errors.New("invalid legacy desktop command line")
	}
	line := unsafe.Slice(header.Buffer, int(header.Length)/2)
	for _, ch := range line {
		if ch == 0 {
			return "", errors.New("ambiguous legacy desktop command line")
		}
	}
	args, err := windows.DecomposeCommandLine(windows.UTF16ToString(line))
	if err != nil || len(args) == 0 || args[0] == "" {
		return "", errors.New("cannot parse legacy desktop command line")
	}
	return launchRoot(args[1:])
}

func launchRoot(args []string) (string, error) {
	var root string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value, ok := strings.CutPrefix(arg, "--data-root=")
		if arg == "--data-root" && i+1 < len(args) {
			i++
			value, ok = args[i], true
		}
		if !ok && !strings.HasPrefix(arg, "--data-root") {
			continue
		}
		if !ok || root != "" || !absolutePath(value) {
			return "", errors.New("ambiguous legacy desktop data root")
		}
		root = value
	}
	return root, nil
}

func absolutePath(path string) bool {
	return filepath.IsAbs(path) && strings.TrimSpace(path) == path && !strings.ContainsRune(path, 0)
}

// Read just the location settings of the verified same-user legacy desktop.
// Foreign addresses are integer offsets, never pointers into this process.
func legacyScope(process windows.Handle) (map[string]string, error) {
	var info windows.PROCESS_BASIC_INFORMATION
	if err := windows.NtQueryInformationProcess(process, windows.ProcessBasicInformation, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return nil, err
	}
	read := func(addr uintptr, dest unsafe.Pointer, size uintptr) error {
		var n uintptr
		if err := windows.ReadProcessMemory(process, addr, (*byte)(dest), size, &n); err != nil {
			return err
		}
		if n != size {
			return errors.New("incomplete legacy location scope")
		}
		return nil
	}
	var params, env, size uintptr
	var layout windows.RTL_USER_PROCESS_PARAMETERS
	if err := read(uintptr(unsafe.Pointer(info.PebBaseAddress))+unsafe.Offsetof(windows.PEB{}.ProcessParameters), unsafe.Pointer(&params), unsafe.Sizeof(params)); err != nil {
		return nil, err
	}
	if err := read(params+unsafe.Offsetof(layout.Environment), unsafe.Pointer(&env), unsafe.Sizeof(env)); err != nil {
		return nil, err
	}
	if err := read(params+unsafe.Offsetof(layout.EnvironmentSize), unsafe.Pointer(&size), unsafe.Sizeof(size)); err != nil {
		return nil, err
	}
	if size < 4 || size%2 != 0 || size > 2<<20 {
		return nil, errors.New("invalid legacy location scope size")
	}
	block := make([]uint16, size/2)
	defer clear(block)
	if err := read(env, unsafe.Pointer(&block[0]), size); err != nil {
		return nil, err
	}
	scope := make(map[string]string)
	for len(block) > 0 {
		i := slices.Index(block, uint16(0))
		if i < 0 {
			break
		}
		if i == 0 {
			return scope, nil
		}
		entry := block[:i]
		block = block[i+1:]
		eq := slices.Index(entry, uint16('='))
		if eq <= 0 {
			continue
		}
		key := strings.ToUpper(windows.UTF16ToString(entry[:eq]))
		switch key {
		case "REIMS_GO_LOCATION_FILE", "APPDATA", "REIMS_GO_DATA_ROOT", "USERPROFILE":
			if _, dup := scope[key]; dup {
				return nil, errors.New("ambiguous legacy location scope")
			}
			scope[key] = windows.UTF16ToString(entry[eq+1:])
		}
	}
	return nil, errors.New("incomplete legacy location scope")
}

type guardedRoot struct {
	path string
	info os.FileInfo
	thaw func() error
}

type takeoverGuard struct {
	roots    []guardedRoot
	location string
	fallback string
	unlocks  []func()
}

func (g *takeoverGuard) close() (err error) {
	for _, root := range g.roots {
		err = errors.Join(err, root.thaw())
	}
	for _, unlock := range g.unlocks {
		unlock()
	}
	g.unlocks = nil
	return err
}

func (g *takeoverGuard) add(root string) error {
	if !absolutePath(root) {
		return errors.New("invalid desktop data root")
	}
	info, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("desktop data root is not a directory")
	}
	for _, r := range g.roots {
		if os.SameFile(info, r.info) {
			return nil
		}
	}
	thaw, err := config.TryFreezeVMAdmission(root, "selfupdate")
	if err != nil {
		return errors.Join(ErrUpdateBlockedByNativeSession, err)
	}
	g.roots = append(g.roots, guardedRoot{root, info, thaw})
	if err := journal.NewStore(root).CheckPreflightClean(); err != nil {
		return errors.Join(ErrUpdateBlockedByNativeSession, err)
	}
	return nil
}

func (g *takeoverGuard) refresh() error {
	if g.location == "" {
		return nil
	}
	if err := g.readLocation(); err != nil {
		return err
	}
	// Resolve the on-disk override without config.Load's implicit defaults
	// from the updater's environment. Revisit even previously frozen roots:
	// the old process may have saved a different selection before exiting.
	for i := 0; i < len(g.roots); i++ {
		path := filepath.Join(g.roots[i].path, "reims-go.json")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var cfg *config.Config
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		if cfg == nil {
			return fmt.Errorf("invalid desktop configuration %s", path)
		}
		if cfg.DataRoot != "" {
			if err := g.add(cfg.DataRoot); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *takeoverGuard) readLocation() error {
	raw, err := os.ReadFile(g.location)
	if errors.Is(err, os.ErrNotExist) && g.fallback != "" {
		return g.add(g.fallback)
	}
	if err != nil {
		return err
	}
	var loc struct {
		DataRoot string `json:"data_root"`
	}
	if err := json.Unmarshal(raw, &loc); err != nil {
		return err
	}
	g.fallback = "" // a previously published pointer must never disappear
	return g.add(loc.DataRoot)
}

func (g *takeoverGuard) legacy(process windows.Handle) error {
	launch, err := legacyDataRoot(process)
	if err != nil {
		return err
	}
	scope, err := legacyScope(process)
	if err != nil {
		return err
	}
	envRoot := scope["REIMS_GO_DATA_ROOT"]
	g.location = scope["REIMS_GO_LOCATION_FILE"]
	if g.location == "" {
		g.location = filepath.Join(scope["APPDATA"], "reims-go", "location.json")
		g.fallback = envRoot
		if g.fallback == "" {
			g.fallback = launch
			if launch == "" {
				g.fallback = filepath.Join(scope["USERPROFILE"], "reims-go-data")
				if st, err := os.Stat(`D:\`); err == nil && st.IsDir() {
					g.fallback = `D:\Data\reims-go`
				}
			}
		}
	}
	if !absolutePath(g.location) {
		return errors.New("invalid legacy location path")
	}
	// The updater already holds its own shared lock. Compare the stable
	// sibling lock files, since the location pointer itself can be replaced.
	held, err := os.Stat(config.LocationPath() + ".lock")
	if err != nil {
		return err
	}
	if !fileMatches(g.location+".lock", held) {
		unlock, err := config.LockForUseAt(g.location, i18n.Detect())
		if err != nil {
			return err
		}
		g.unlocks = append(g.unlocks, unlock)
	}
	for _, root := range []string{launch, envRoot} {
		if root != "" {
			if err := g.add(root); err != nil {
				return err
			}
		}
	}
	return g.refresh()
}

// Retain every freeze across exit, replacement and possible rollback.
func admitTakeover(core *corectl.Client, process windows.Handle) (*takeoverGuard, error) {
	unlock, err := config.LockForUse(i18n.Detect())
	if err != nil {
		return nil, err
	}
	g := &takeoverGuard{unlocks: []func(){unlock}}
	switch {
	case core == nil:
		err = g.legacy(process)
	case core.Info.NativeActive:
		err = ErrUpdateBlockedByNativeSession
	default:
		err = g.add(core.Info.DataRoot)
	}
	if err != nil {
		return nil, errors.Join(err, g.close())
	}
	return g, nil
}

func requestExit(core *corectl.Client, legacy func() error) error {
	if core == nil {
		return legacy()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target, err := core.PrepareUpdate(ctx)
	if err != nil {
		return err
	}
	return prociso.WaitProcessExit(ctx, target.CorePID, uint64(target.CoreCreateTime))
}

// Re-check under both native locks and keep them until MoveFileEx returns.
// A legacy agent may have started between preflight and the tray exiting.
func (g *takeoverGuard) replace(from, to string) error {
	if err := g.refresh(); err != nil {
		return err
	}
	for _, root := range g.roots {
		if !fileMatches(root.path, root.info) {
			return errors.New("desktop data root changed during update")
		}
		release, err := corectl.HoldNativeUpdate(root.path)
		if err != nil {
			return err
		}
		defer release()
	}
	return replaceExecutable(from, to)
}

// Keep the startup mutex until the replacement owns the instance lock. Otherwise
// a concurrent launch can acquire the lock from its copy in Downloads first.
func launchReplacement(target string, args []string, windowPID func() uint32) (bool, error) {
	process, err := startDetached(target, args)
	if err != nil {
		return true, err
	}
	defer process.Release()
	var startupErr error
	exited := false
	err = process.WithHandle(func(handle uintptr) {
		h := windows.Handle(handle)
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			core, pid, discoverErr := discoverClient(0)
			if core != nil {
				core.Close()
				if pid == uint32(process.Pid) && core.Info.AppVersion == version.Version {
					return
				}
			} else if discoverErr == nil && windowPID != nil && windowPID() == uint32(process.Pid) {
				return
			}
			event, err := windows.WaitForSingleObject(h, 50)
			if err != nil {
				startupErr = err
				return
			}
			if event == windows.WAIT_OBJECT_0 {
				exited = true
				startupErr = errors.New("the updated client exited before becoming ready")
				return
			}
		}
		startupErr = errors.New("the updated client did not become ready")
	})
	return exited, errors.Join(err, startupErr)
}

func sameUser(process windows.Handle) bool {
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	current, currentErr := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && currentErr == nil && !token.IsElevated() && user.User.Sid.Equals(current.User.Sid)
}

func probeVersion(exe string) (string, error) {
	// Older releases expose their version through the CLI. Give the probe
	// its own data directory since their CLI loads config before dispatch.
	dir, err := os.MkdirTemp("", "reims-go-version-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cmd := executil.CommandHidden(ctx, exe, "--data-root="+dir, "version")
	cmd.Dir = dir
	cmd.Env = envutil.MergeEnv(os.Environ(), map[string]string{
		"REIMS_GO_LOCATION_FILE": filepath.Join(dir, "location.json"),
	}, "")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] != "reims-go" || version.Compare(fields[1], "") <= 0 {
		return "", errors.New("could not identify the client version")
	}
	return fields[1], nil
}

func isNewerClient(newVersion string, newBuild *debug.BuildInfo, oldVersion string, oldBuild *debug.BuildInfo) bool {
	newBase, _, newDev := strings.Cut(newVersion, "-dev-")
	oldBase, _, oldDev := strings.Cut(oldVersion, "-dev-")
	if newDev && oldDev && newBase == oldBase {
		// Rolling release version suffixes are commit IDs, which have no
		// meaningful order. Use the source commit timestamps when available.
		previous := buildTime(oldBuild)
		return newVersion != oldVersion && !previous.IsZero() && buildTime(newBuild).After(previous)
	}
	return version.Compare(newVersion, oldVersion) > 0
}

func buildTime(info *debug.BuildInfo) time.Time {
	for _, setting := range info.Settings {
		if setting.Key == "vcs.time" {
			stamp, _ := time.Parse(time.RFC3339, setting.Value)
			return stamp
		}
	}
	return time.Time{}
}

func fileMatches(path string, expected os.FileInfo) bool {
	current, err := os.Stat(path)
	return err == nil && os.SameFile(current, expected)
}

func closeClient(process windows.Handle, pid uint32) error {
	// The Wails instance window can appear before startup creates the tray.
	// A successful post only requests exit. Wait for all shutdown hooks.
	for i := 0; i < 20; i++ {
		if event, err := windows.WaitForSingleObject(process, 100); event == windows.WAIT_OBJECT_0 || err != nil {
			return err
		}
		if tray.RequestQuit(pid) {
			event, err := windows.WaitForSingleObject(process, 15_000)
			if event == windows.WAIT_OBJECT_0 || err != nil {
				return err
			}
			return errors.New("the older client did not finish closing")
		}
	}
	return errors.New("the older client's tray window is unavailable")
}

func stageExecutable(src, target, pattern string) (string, error) {
	file, err := os.CreateTemp(filepath.Dir(target), pattern)
	if err != nil {
		return "", err
	}
	if err := errors.Join(writeExecutable(src, file), file.Close()); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func replaceExecutable(from, to string) error {
	return windows.MoveFileEx(windows.StringToUTF16Ptr(from), windows.StringToUTF16Ptr(to),
		windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func ReportTakeoverError(err error) {
	fmt.Fprintln(os.Stderr, err)
	message := "Reims-Go couldn't replace the older client."
	if i18n.Detect() == i18n.ZhCN {
		message = "Reims-Go 未能替换旧版客户端。"
	}
	_, _ = windows.MessageBox(0, windows.StringToUTF16Ptr(message+"\n\n"+err.Error()),
		windows.StringToUTF16Ptr("Reims-Go"), windows.MB_OK|windows.MB_ICONWARNING)
}

var goBuildInfoMagic = []byte("\xff Go buildinf:")

// readPEBuildInfo reads Go 1.18+ embedded buildinfo directly from a Windows PE
// executable without importing debug/buildinfo (which pulls debug/elf,
// debug/plan9obj, internal/xcoff, debug/dwarf, and internal/zstd into the
// client binary).
func readPEBuildInfo(path string) (*debug.BuildInfo, error) {
	f, err := pe.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	const buildInfoHeaderSize = 32
	for _, sec := range f.Sections {
		if sec.Size < buildInfoHeaderSize || sec.Name == ".text" {
			continue
		}
		data, err := sec.Data()
		if err != nil {
			continue
		}
		for off := 0; off+buildInfoHeaderSize <= len(data); {
			idx := bytes.Index(data[off:], goBuildInfoMagic)
			if idx < 0 {
				break
			}
			pos := off + idx
			if pos+buildInfoHeaderSize > len(data) {
				break
			}
			if pos%16 != 0 {
				off = pos + 1
				continue
			}
			flags := data[pos+15]
			if flags&0x2 == 0 {
				return nil, errors.New("unsupported legacy Go buildinfo format")
			}
			rest := data[pos+buildInfoHeaderSize:]
			ver, rest, ok := readVarintString(rest)
			if !ok {
				return nil, errors.New("malformed Go buildinfo version")
			}
			mod, _, ok := readVarintString(rest)
			if !ok {
				return nil, errors.New("malformed Go buildinfo module data")
			}
			if len(mod) >= 33 && mod[len(mod)-17] == '\n' {
				mod = mod[16 : len(mod)-16]
			}
			bi, err := debug.ParseBuildInfo(mod)
			if err != nil {
				return nil, err
			}
			bi.GoVersion = ver
			return bi, nil
		}
	}
	return nil, errors.New("Go buildinfo not found in PE executable")
}

func readVarintString(b []byte) (string, []byte, bool) {
	n, read := binary.Uvarint(b)
	if read <= 0 || n > uint64(len(b)-read) {
		return "", nil, false
	}
	end := read + int(n)
	return string(b[read:end]), b[end:], true
}
