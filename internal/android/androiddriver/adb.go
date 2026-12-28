// Package androiddriver implements the Reims-Go Android guest driver backed by
// the standalone Rust WHP runtime reims-vmm (zero QEMU), supporting UEFI
// x86_64 Android ISOs (Bliss OS / Android-x86), sparse persistent data disks,
// virtio-gpu/input ConsoleDriver, and built-in ADB integration.
package androiddriver

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/executil"
)

// ADBClient defaults to the guest's forwarded loopback adbd port. Only
// explicit configuration selects an external executable or smart socket.
type ADBClient struct {
	DataRoot   string
	ExePath    string
	ServerAddr string
}

// ResolveExecutable locates adb.exe from explicit config, DataRoot tools/images
// cache (auto-extracting official platform-tools-latest-windows.zip when
// present), local Android SDK, or PATH.
func (a *ADBClient) ResolveExecutable() (string, error) {
	if p := strings.TrimSpace(a.ExePath); a.ExePath != "" {
		if !isFile(p) {
			return "", fmt.Errorf("configured adb executable %q not found", p)
		}
		return p, nil
	}
	root := strings.TrimSpace(a.DataRoot)
	var zipErr error
	if root != "" {
		candidates := []string{
			filepath.Join(root, "tools", "platform-tools", "adb.exe"),
			filepath.Join(root, "images", "android-tools", "platform-tools", "adb.exe"),
		}
		for _, c := range candidates {
			if isFile(c) {
				return c, nil
			}
		}
		zipCandidate := filepath.Join(root, "images", "android-tools", "platform-tools-latest-windows.zip")
		if isFile(zipCandidate) {
			dstRoot := filepath.Join(root, "tools")
			if err := extractPlatformToolsZip(zipCandidate, dstRoot); err != nil {
				zipErr = err
			} else {
				extracted := filepath.Join(dstRoot, "platform-tools", "adb.exe")
				if isFile(extracted) {
					return extracted, nil
				}
				zipErr = errors.New("extracted platform-tools archive is missing adb.exe")
			}
		}
	}
	if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
		sdkADB := filepath.Join(localApp, "Android", "Sdk", "platform-tools", "adb.exe")
		if isFile(sdkADB) {
			return sdkADB, nil
		}
	}
	if found, err := exec.LookPath("adb.exe"); err == nil && found != "" {
		return found, nil
	}
	if found, err := exec.LookPath("adb"); err == nil && found != "" {
		return found, nil
	}
	if zipErr != nil {
		return "", fmt.Errorf("adb executable not found (platform-tools zip extraction failed: %w)", zipErr)
	}
	return "", errors.New("adb executable not found (install official Android platform-tools)")
}

// Connect runs `adb connect <serial>`.
func (a *ADBClient) Connect(ctx context.Context, serial string) (string, error) {
	serial = strings.TrimSpace(serial)
	if a.ExePath != "" {
		return a.run(ctx, "connect", serial)
	}
	s, err := a.open(ctx, serial, "")
	if err != nil {
		return "", err
	}
	defer s.Close()
	return "connected to " + serial, nil
}

// Shell executes a shell command on the specified adb serial target.
func (a *ADBClient) Shell(ctx context.Context, serial string, args ...string) (string, error) {
	if a.ExePath == "" {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		s, err := a.open(ctx, strings.TrimSpace(serial), "shell:"+strings.Join(args, " "))
		if err != nil {
			return "", err
		}
		defer s.Close()
		const limit = 16 << 20
		out, err := io.ReadAll(io.LimitReader(s, limit+1))
		if len(out) > limit {
			return "", errors.New("ADB shell output exceeds 16 MiB")
		}
		return strings.TrimSpace(string(out)), adbError(ctx, err)
	}
	full := append([]string{"-s", strings.TrimSpace(serial), "shell"}, args...)
	return a.run(ctx, full...)
}

// InstallAPK installs a local APK file onto the specified adb serial target.
func (a *ADBClient) InstallAPK(ctx context.Context, serial, apkPath string) (string, error) {
	if !isFile(apkPath) {
		return "", fmt.Errorf("APK file %q does not exist", apkPath)
	}
	if a.ExePath != "" {
		return a.run(ctx, "-s", strings.TrimSpace(serial), "install", "-r", apkPath)
	}
	remote := "/data/local/tmp/reims-" + rand.Text() + ".apk"
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = a.Shell(cleanup, serial, "rm", "-f", remote)
	}()
	if err := a.Push(ctx, serial, apkPath, remote); err != nil {
		return "", err
	}
	out, err := a.Shell(ctx, serial, "pm", "install", "-r", remote)
	if err == nil && !strings.HasSuffix(out, "Success") {
		err = fmt.Errorf("ADB install: %s", out)
	}
	return out, err
}

// KillServer terminates the host adb daemon so no background process lingers.
func (a *ADBClient) KillServer(ctx context.Context) error {
	if a.ExePath == "" {
		return nil
	}
	_, err := a.run(ctx, "kill-server")
	return err
}

func (a *ADBClient) run(ctx context.Context, args ...string) (string, error) {
	exe, err := a.ResolveExecutable()
	if err != nil {
		return "", err
	}
	cmd := executil.CommandHidden(ctx, exe, args...)
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return trimmed, fmt.Errorf("adb %s: %w (%s)", strings.Join(args, " "), err, trimmed)
	}
	return trimmed, nil
}

const (
	maxADBZipEntries    = 512
	maxADBZipEntryBytes = 64 << 20  // 64 MiB per file cap
	maxADBZipTotalBytes = 128 << 20 // 128 MiB total expanded cap
)

func extractPlatformToolsZip(zipPath, dstRoot string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open platform-tools zip: %w", err)
	}
	defer zr.Close()
	if len(zr.File) > maxADBZipEntries {
		return fmt.Errorf("platform-tools zip has %d entries (exceeds limit %d)", len(zr.File), maxADBZipEntries)
	}

	absRoot, err := filepath.Abs(dstRoot)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return err
	}

	stageRoot, err := os.MkdirTemp(absRoot, ".platform-tools-stage-*")
	if err != nil {
		return fmt.Errorf("create platform-tools staging dir: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stageRoot)
		}
	}()
	stagePrefix := strings.ToLower(stageRoot) + string(os.PathSeparator)

	var totalWritten int64
	for _, f := range zr.File {
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink entry in platform-tools zip: %q", f.Name)
		}
		rel := filepath.Clean(filepath.FromSlash(f.Name))
		if rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return fmt.Errorf("unsafe zip entry path %q", f.Name)
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 0 || !strings.EqualFold(parts[0], "platform-tools") {
			return fmt.Errorf("unexpected platform-tools zip entry outside platform-tools/: %q", f.Name)
		}
		target := filepath.Join(stageRoot, rel)
		if !strings.HasPrefix(strings.ToLower(target), stagePrefix) {
			return fmt.Errorf("zip entry escapes staging directory: %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		remaining := maxADBZipTotalBytes - totalWritten
		if remaining <= 0 {
			return fmt.Errorf("platform-tools zip expanded size exceeds limit %d bytes", maxADBZipTotalBytes)
		}
		entryCap := min(int64(maxADBZipEntryBytes), remaining)
		n, err := copyZipEntryBounded(f, target, entryCap)
		if err != nil {
			return err
		}
		totalWritten += n
	}

	stagedTools := filepath.Join(stageRoot, "platform-tools")
	adbPath := filepath.Join(stagedTools, "adb.exe")
	info, err := os.Stat(adbPath)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return errors.New("platform-tools zip missing valid platform-tools/adb.exe")
	}

	finalTools := filepath.Join(absRoot, "platform-tools")
	if _, err := os.Stat(finalTools); err == nil {
		// Another extraction may already have published platform-tools.
		if isFile(filepath.Join(finalTools, "adb.exe")) {
			return nil
		}
		backup := filepath.Join(absRoot, ".platform-tools-old-"+filepath.Base(stageRoot))
		if err := os.Rename(finalTools, backup); err != nil {
			return fmt.Errorf("replace existing platform-tools directory: %w", err)
		}
		if err := os.Rename(stagedTools, finalTools); err != nil {
			_ = os.Rename(backup, finalTools)
			return fmt.Errorf("publish platform-tools directory: %w", err)
		}
		_ = os.RemoveAll(backup)
		_ = os.RemoveAll(stageRoot)
		committed = true
		return nil
	}
	if err := os.Rename(stagedTools, finalTools); err != nil {
		return fmt.Errorf("publish platform-tools directory: %w", err)
	}
	_ = os.RemoveAll(stageRoot)
	committed = true
	return nil
}

func copyZipEntryBounded(f *zip.File, dst string, maxBytes int64) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(rc, maxBytes+1))
	if err != nil {
		_ = out.Close()
		return n, err
	}
	if n > maxBytes {
		_ = out.Close()
		return n, fmt.Errorf("zip entry %q exceeds size budget (%d bytes)", f.Name, maxBytes)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return n, err
	}
	return n, out.Close()
}
