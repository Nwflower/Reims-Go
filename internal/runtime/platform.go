package runtime

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
)

// ErrLinuxRuntimeNotPublished is returned when Linux runtime fetch finds no
// matching portable bundle. Local archive install remains available.
var ErrLinuxRuntimeNotPublished = errors.New("Linux runtime not published")

// HostRuntimeArchiveName is the portable runtime asset name for this host.
func HostRuntimeArchiveName(commit string) string {
	prefix := hostRuntimeArchivePrefix()
	if prefix == "" || strings.TrimSpace(commit) == "" {
		return ""
	}
	return prefix + commit + ".tar.zst"
}

func isFyRunArchive(name, commit string) bool {
	platform := HostRuntimePlatform()
	if platform == "" || !isSafeRuntimeSegment(commit) {
		return false
	}
	base := "fyrun-runtime-" + platform + "-" + commit
	return name == base+".zip" || name == base+".tar.zst"
}

func hostRuntimeArchivePrefix() string {
	switch runtime.GOOS {
	case "windows":
		return "reims-runtime-win-x64-"
	case "linux":
		if runtime.GOARCH == "amd64" {
			return "reims-runtime-linux-x64-"
		}
		return ""
	default:
		// Non-Linux hosts without a native portable QEMU runtime (e.g. macOS
		// tests exercising release parsing) use the Windows x64 archive layout.
		return "reims-runtime-win-x64-"
	}
}

// HostRuntimePlatform is the manifest platform required on this host.
func HostRuntimePlatform() string {
	switch runtime.GOOS {
	case "windows":
		if runtime.GOARCH == "amd64" {
			return "windows-x86_64"
		}
	case "linux":
		if runtime.GOARCH == "amd64" {
			return "linux-x86_64"
		}
	}
	return ""
}

func defaultRequiredFiles() []string {
	if runtime.GOOS == "windows" {
		return []string{"bin/reims-ctl.exe", "qemu/bin/qemu-system-x86_64.exe"}
	}
	return []string{"bin/reims-ctl", "qemu/bin/qemu-system-x86_64"}
}

func validateHostPlatform(m Manifest) error {
	want := HostRuntimePlatform()
	got := strings.TrimSpace(m.Platform)
	if want == "" || got == "" || got == want {
		return nil
	}
	return fmt.Errorf("runtime platform %q does not match this host (%s)", got, want)
}

func unpublishedLinuxRuntime(sawHostArchive bool) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if runtime.GOARCH != "amd64" {
		return fmt.Errorf("%w: linux/%s is unsupported", ErrLinuxRuntimeNotPublished, runtime.GOARCH)
	}
	if !sawHostArchive {
		return ErrLinuxRuntimeNotPublished
	}
	return nil
}
