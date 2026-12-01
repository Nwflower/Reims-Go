package host

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveDirectoryVolume(t *testing.T) {
	dir := t.TempDir()
	volume, err := ResolveDirectoryVolume(dir)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || !strings.EqualFold(canonical, volume.CanonicalPath) {
		t.Fatalf("canonical path = %q, want %q, error %v", volume.CanonicalPath, canonical, err)
	}
	if runtime.GOOS == "windows" && (volume.VolumeGUID == "" || volume.DriveLetter == "") {
		t.Fatalf("missing Windows volume identity: %+v", volume)
	}
	for _, drive := range ListDrives() {
		if drive.VolumeGUID != "" && strings.EqualFold(drive.Root, filepath.VolumeName(canonical)+string(os.PathSeparator)) {
			if !strings.EqualFold(drive.VolumeGUID, volume.VolumeGUID) || volume.FixedInternal == drive.External {
				t.Fatalf("directory volume %+v differs from drive %+v", volume, drive)
			}
		}
	}
	opened, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	resolvedOpen, err := ResolveOpenDirectoryVolume(dir, opened)
	if closeErr := opened.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || resolvedOpen != volume {
		t.Fatalf("opened directory volume: %+v, %v", resolvedOpen, err)
	}
	if volume.IsVolumeRoot {
		t.Fatalf("ordinary directory reported as a volume root: %+v", volume)
	}
	diskRoot := filepath.VolumeName(canonical) + string(os.PathSeparator)
	if root, err := ResolveDirectoryVolume(diskRoot); err != nil || !root.IsVolumeRoot {
		t.Fatalf("volume root %q: %+v, %v", diskRoot, root, err)
	}
	if runtime.GOOS != "windows" && !volume.FixedInternal {
		t.Fatal("expected non-Windows volume to be fixed and internal")
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", `\\server\share`, "//server/share", `\\?\C:\path`, `\\.\C:\path`, file} {
		if _, err := ResolveDirectoryVolume(path); !errors.Is(err, os.ErrInvalid) {
			t.Errorf("ResolveDirectoryVolume(%q) = %v, want invalid", path, err)
		}
	}
}
