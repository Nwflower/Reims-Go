// Package androiddriver implements the Reims-Go Android guest driver backed by
// the standalone Rust WHP runtime reims-vmm (zero QEMU), supporting UEFI
// x86_64 Android ISOs (Bliss OS / Android-x86), sparse persistent data disks,
// virtio-gpu/input ConsoleDriver, and official platform-tools ADB integration.
package androiddriver

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/executil"
)

// ADBClient locates or extracts the official Google Android platform-tools
// adb.exe binary and runs hidden adb commands against a VM's forwarded port.
type ADBClient struct {
	DataRoot string
	ExePath  string
}

// ResolveExecutable locates adb.exe from explicit config, DataRoot tools/images
// cache (auto-extracting official platform-tools-latest-windows.zip when
// present), local Android SDK, or PATH.
func (a *ADBClient) ResolveExecutable() (string, error) {
	if p := strings.TrimSpace(a.ExePath); p != "" && isFile(p) {
		return p, nil
	}
	root := strings.TrimSpace(a.DataRoot)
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
				return "", err
			}
			extracted := filepath.Join(dstRoot, "platform-tools", "adb.exe")
			if isFile(extracted) {
				return extracted, nil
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
	return "", errors.New("adb executable not found (install official Android platform-tools)")
}

// Connect runs `adb connect <serial>`.
func (a *ADBClient) Connect(ctx context.Context, serial string) (string, error) {
	return a.run(ctx, "connect", strings.TrimSpace(serial))
}

// Shell executes a shell command on the specified adb serial target.
func (a *ADBClient) Shell(ctx context.Context, serial string, args ...string) (string, error) {
	full := append([]string{"-s", strings.TrimSpace(serial), "shell"}, args...)
	return a.run(ctx, full...)
}

// InstallAPK installs a local APK file onto the specified adb serial target.
func (a *ADBClient) InstallAPK(ctx context.Context, serial, apkPath string) (string, error) {
	if !isFile(apkPath) {
		return "", fmt.Errorf("APK file %q does not exist", apkPath)
	}
	return a.run(ctx, "-s", strings.TrimSpace(serial), "install", "-r", apkPath)
}

// KillServer terminates the host adb daemon so no background process lingers.
func (a *ADBClient) KillServer(ctx context.Context) error {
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

func extractPlatformToolsZip(zipPath, dstRoot string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open platform-tools zip: %w", err)
	}
	defer zr.Close()

	absRoot, err := filepath.Abs(dstRoot)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absRoot, 0o755); err != nil {
		return err
	}
	prefix := strings.ToLower(absRoot) + string(os.PathSeparator)

	for _, f := range zr.File {
		rel := filepath.Clean(filepath.FromSlash(f.Name))
		if rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return fmt.Errorf("unsafe zip entry path %q", f.Name)
		}
		target := filepath.Join(absRoot, rel)
		if !strings.HasPrefix(strings.ToLower(target), prefix) {
			return fmt.Errorf("zip entry escapes target directory: %q", f.Name)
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
		if err := copyZipEntry(f, target); err != nil {
			return err
		}
	}
	return nil
}

func copyZipEntry(f *zip.File, dst string) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
