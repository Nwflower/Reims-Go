//go:build windows && !bindings

package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/selfupdate"
	"golang.org/x/sys/windows"
)

const (
	webviewProfileDirName  = "EBWebView"
	webviewMigratePrefix   = ".migrate-ebwebview-"
	webviewFallbackDirName = "webview2-fallback"
)

var (
	webviewRetryDelays = []time.Duration{
		100 * time.Millisecond,
		150 * time.Millisecond,
		250 * time.Millisecond,
		400 * time.Millisecond,
		600 * time.Millisecond,
		1000 * time.Millisecond,
	}
	webviewMigrateLockTimeout    = 15 * time.Second
	webviewTakeoverMigrateBudget = 4 * time.Second
	webviewRenameFn              = os.Rename
	webviewNowFn                 = time.Now
)

var skippableWebviewCacheDirs = map[string]bool{
	"crashpad":                            true,
	"grshadercache":                       true,
	"graphitedawncache":                   true,
	"shadercache":                         true,
	"default/cache":                       true,
	"default/code cache":                  true,
	"default/gpucache":                    true,
	"default/dawngraphitecache":           true,
	"default/dawnwebgpucache":             true,
	"default/service worker/cachestorage": true,
	"default/service worker/scriptcache":  true,
}

type webviewPaths struct {
	cacheDir        string
	configDir       string
	locationFile    string
	exeName         string
	firstRun        bool
	devBuild        bool
	migrateLockName string
	migrateBudget   time.Duration
}

func isDevWebviewBuild() bool {
	return errors.Is(selfupdate.Supported(), selfupdate.ErrDevBuild)
}

func currentWebviewPaths(firstRun, takeoverRelaunch bool) webviewPaths {
	cacheDir, _ := os.UserCacheDir()
	configDir, _ := os.UserConfigDir()
	exeName := ""
	if exe, err := os.Executable(); err == nil {
		exeName = filepath.Base(exe)
	}
	dev := isDevWebviewBuild()
	migrateLockName := ""
	if !firstRun && !dev && cli.InstanceID != "" {
		migrateLockName = cli.InstanceID + "-webview-migrate"
	}
	var migrateBudget time.Duration
	if takeoverRelaunch {
		migrateBudget = webviewTakeoverMigrateBudget
	}
	return webviewPaths{
		cacheDir:        cacheDir,
		configDir:       configDir,
		locationFile:    strings.TrimSpace(os.Getenv("REIMS_GO_LOCATION_FILE")),
		exeName:         exeName,
		firstRun:        firstRun,
		devBuild:        dev,
		migrateLockName: migrateLockName,
		migrateBudget:   migrateBudget,
	}
}

func prepareWebviewUserData(firstRun, takeoverRelaunch bool) string {
	return prepareWebviewUserDataWithPaths(currentWebviewPaths(firstRun, takeoverRelaunch))
}

func prepareWebviewUserDataWithPaths(p webviewPaths) string {
	target := resolveWebviewUserDataPath(p)
	if target == "" {
		return ""
	}
	if p.firstRun || p.devBuild || p.configDir == "" {
		if err := os.MkdirAll(target, 0o755); err != nil {
			return ""
		}
		return target
	}
	var deadline time.Time
	if p.migrateBudget > 0 {
		deadline = webviewNowFn().Add(p.migrateBudget)
	}
	activePath := ""
	locked := withWebviewMigrationLock(p.migrateLockName, deadline, func() {
		if err := os.MkdirAll(target, 0o755); err != nil {
			return
		}
		activePath = migrateLegacyWebviewProfile(p.configDir, target, p.exeName, deadline)
	})
	if !locked {
		return fallbackUnmigratedWebviewPath(target)
	}
	return activePath
}

// fallbackUnmigratedWebviewPath avoids creating a blank target\EBWebView (which
// would block future legacy migration) and also avoids returning "" (which
// would create a newer Roaming\<exe>\EBWebView that shadows older legacy
// profiles) when migration cannot acquire its mutex in time.
func fallbackUnmigratedWebviewPath(target string) string {
	dstProfile := filepath.Join(target, webviewProfileDirName)
	if fi, err := os.Lstat(dstProfile); err == nil && !isEmptyRealDir(dstProfile, fi) {
		return target
	}
	return filepath.Join(filepath.Dir(target), webviewFallbackDirName)
}

func resolveWebviewUserDataPath(p webviewPaths) string {
	if p.firstRun {
		if p.locationFile == "" {
			return ""
		}
		absLoc, err := filepath.Abs(p.locationFile)
		if err != nil {
			return ""
		}
		return filepath.Join(filepath.Dir(absLoc), "webview2")
	}
	leaf := "webview2"
	if p.devBuild {
		leaf = "webview2-dev"
	}
	if cacheDir := strings.TrimSpace(p.cacheDir); cacheDir != "" && filepath.IsAbs(cacheDir) {
		return filepath.Join(cacheDir, "reims-go", leaf)
	}
	if configDir := strings.TrimSpace(p.configDir); configDir != "" && filepath.IsAbs(configDir) {
		return filepath.Join(configDir, "reims-go", leaf)
	}
	return ""
}

func withWebviewMigrationLock(mutexName string, deadline time.Time, fn func()) bool {
	if mutexName == "" {
		fn()
		return true
	}
	namePtr, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return false
	}
	timeout := webviewMigrateLockTimeout
	if timeout < 0 {
		timeout = 0
	}
	if !deadline.IsZero() {
		rem := deadline.Sub(webviewNowFn())
		if rem <= 0 {
			return false
		}
		if rem < timeout {
			timeout = rem
		}
	}
	waitMS := uint32(timeout / time.Millisecond)
	if timeout > 0 && waitMS == 0 {
		waitMS = 1
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h, err := windows.CreateMutex(nil, false, namePtr)
	if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, waitMS)
	if err != nil || (event != windows.WAIT_OBJECT_0 && event != windows.WAIT_ABANDONED) {
		return false
	}
	defer func() { _ = windows.ReleaseMutex(h) }()
	fn()
	return true
}

func migrateLegacyWebviewProfile(roamingDir, targetDir, exeName string, deadline time.Time) string {
	dstProfile := filepath.Join(targetDir, webviewProfileDirName)
	if fi, err := os.Lstat(dstProfile); err == nil {
		if !isEmptyRealDir(dstProfile, fi) {
			return targetDir
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return targetDir
	}
	cleanupStaleMigrationDirs(targetDir)

	candDir, srcProfile := findNewestLegacyWebviewProfile(roamingDir, targetDir, exeName)
	if srcProfile == "" {
		return targetDir
	}
	// Always copy atomically and preserve the legacy profile in AppData\Roaming
	// so rolling back to an older client never loses its original data.
	if err := copyWebviewProfileAtomically(srcProfile, dstProfile, targetDir, deadline); err == nil {
		return targetDir
	}
	if fi, statErr := os.Lstat(dstProfile); statErr == nil && !isEmptyRealDir(dstProfile, fi) {
		return targetDir
	}
	return candDir
}

func cleanupStaleMigrationDirs(targetDir string) {
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), webviewMigratePrefix) {
			_ = os.RemoveAll(filepath.Join(targetDir, entry.Name()))
		}
	}
}

func findNewestLegacyWebviewProfile(roamingDir, targetDir, exeName string) (string, string) {
	entries, err := os.ReadDir(roamingDir)
	if err != nil {
		return "", ""
	}
	var bestCand, bestProfile string
	var bestMod time.Time
	for _, entry := range entries {
		name := entry.Name()
		if !isLegacyWebviewDirName(name, exeName) {
			continue
		}
		dir := filepath.Join(roamingDir, name)
		if samePath(dir, targetDir) || !isRealDir(dir) {
			continue
		}
		profile := findRealChildDir(dir, webviewProfileDirName)
		if profile == "" {
			continue
		}
		mod := webviewProfileModTime(profile)
		if bestProfile == "" || mod.After(bestMod) || (mod.Equal(bestMod) && strings.EqualFold(name, exeName)) {
			bestCand = dir
			bestProfile = profile
			bestMod = mod
		}
	}
	return bestCand, bestProfile
}

func webviewProfileModTime(profileDir string) time.Time {
	candidates := []string{
		filepath.Join(profileDir, "Local State"),
		filepath.Join(profileDir, "Default", "Preferences"),
		filepath.Join(profileDir, "Default", "Local Storage", "leveldb"),
		profileDir,
	}
	var newest time.Time
	for _, path := range candidates {
		if fi, err := os.Lstat(path); err == nil && !isReparsePoint(fi) {
			if fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
		}
	}
	return newest
}

func isLegacyWebviewDirName(name, exeName string) bool {
	lower := strings.ToLower(name)
	if !strings.HasSuffix(lower, ".exe") {
		return false
	}
	if lower == "reims-go.exe" ||
		strings.HasPrefix(lower, "reims-go-") ||
		strings.HasPrefix(lower, "reims-go ") ||
		strings.HasPrefix(lower, "reims-go(") {
		return true
	}
	return exeName != "" && strings.EqualFold(name, exeName)
}

func isEmptyRealDir(path string, fi os.FileInfo) bool {
	if fi == nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || isReparsePoint(fi) {
		return false
	}
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}

func findRealChildDir(parent, wantName string) string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), wantName) {
			full := filepath.Join(parent, entry.Name())
			if isRealDir(full) {
				return full
			}
			return ""
		}
	}
	return ""
}

func isRealDir(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || isReparsePoint(fi) {
		return false
	}
	return true
}

func isReparsePoint(fi os.FileInfo) bool {
	data, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	fiA, errA := os.Lstat(a)
	fiB, errB := os.Lstat(b)
	return errA == nil && errB == nil && os.SameFile(fiA, fiB)
}

func deadlineReached(deadline time.Time) bool {
	return !deadline.IsZero() && !webviewNowFn().Before(deadline)
}

func retryOnSharingLock(deadline time.Time, op func() error) error {
	err := op()
	for _, delay := range webviewRetryDelays {
		if err == nil || !isTransientLockError(err) {
			return err
		}
		if !deadline.IsZero() && deadline.Sub(webviewNowFn()) <= delay {
			return err
		}
		time.Sleep(delay)
		err = op()
	}
	return err
}

func renameWithSharingRetry(src, dst string, deadline time.Time) error {
	return retryOnSharingLock(deadline, func() error {
		return webviewRenameFn(src, dst)
	})
}

func openWithSharingRetry(path string, deadline time.Time) (*os.File, error) {
	var file *os.File
	err := retryOnSharingLock(deadline, func() error {
		f, openErr := os.Open(path)
		if openErr != nil {
			return openErr
		}
		file = f
		return nil
	})
	return file, err
}

func isTransientLockError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func isSkippableWebviewCacheDir(rel string) bool {
	return skippableWebviewCacheDirs[strings.ToLower(filepath.ToSlash(rel))]
}

func copyWebviewProfileAtomically(src, dst, targetDir string, deadline time.Time) error {
	if deadlineReached(deadline) {
		return context.DeadlineExceeded
	}
	staging, err := os.MkdirTemp(targetDir, webviewMigratePrefix+"*")
	if err != nil {
		return err
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(staging)
		}
	}()
	if err := copyDirTree(src, staging, deadline); err != nil {
		return err
	}
	if fi, err := os.Lstat(dst); err == nil && isEmptyRealDir(dst, fi) {
		_ = os.Remove(dst)
	}
	if err := renameWithSharingRetry(staging, dst, deadline); err != nil {
		return err
	}
	succeeded = true
	return nil
}

func copyDirTree(srcRoot, dstRoot string, deadline time.Time) error {
	return filepath.WalkDir(srcRoot, func(srcPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if deadlineReached(deadline) {
			return context.DeadlineExceeded
		}
		rel, err := filepath.Rel(srcRoot, srcPath)
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() && isSkippableWebviewCacheDir(rel) {
			return filepath.SkipDir
		}
		fi, err := os.Lstat(srcPath)
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 || isReparsePoint(fi) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		dstPath := filepath.Join(dstRoot, rel)
		if fi.IsDir() {
			return os.MkdirAll(dstPath, 0o755)
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		return copyFile(srcPath, dstPath, fi.Mode().Perm(), deadline)
	})
}

func copyFile(src, dst string, perm fs.FileMode, deadline time.Time) error {
	if deadlineReached(deadline) {
		return context.DeadlineExceeded
	}
	in, err := openWithSharingRetry(src, deadline)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	buf := make([]byte, 32*1024)
	for {
		if deadlineReached(deadline) {
			_ = out.Close()
			return context.DeadlineExceeded
		}
		n, readErr := in.Read(buf)
		if n > 0 {
			if _, writeErr := out.Write(buf[:n]); writeErr != nil {
				_ = out.Close()
				return writeErr
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = out.Close()
			return readErr
		}
	}
	return out.Close()
}
