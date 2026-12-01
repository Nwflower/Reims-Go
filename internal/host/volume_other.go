//go:build !windows

package host

import (
	"os"
	"path/filepath"
)

func ResolveDirectoryVolume(dir string) (DirectoryVolume, error) {
	if invalidDirectoryPath(dir) {
		return DirectoryVolume{}, os.ErrInvalid
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return DirectoryVolume{}, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return DirectoryVolume{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return DirectoryVolume{}, err
	}
	if !info.IsDir() {
		return DirectoryVolume{}, os.ErrInvalid
	}
	return DirectoryVolume{CanonicalPath: resolved, FixedInternal: true, IsVolumeRoot: filepath.Dir(resolved) == resolved}, nil
}

// ResolveOpenDirectoryVolume verifies the path still identifies the opened directory.
func ResolveOpenDirectoryVolume(dir string, opened *os.File) (DirectoryVolume, error) {
	volume, err := ResolveDirectoryVolume(dir)
	if err != nil {
		return DirectoryVolume{}, err
	}
	info, err := os.Stat(volume.CanonicalPath)
	if err != nil {
		return DirectoryVolume{}, err
	}
	openedInfo, err := opened.Stat()
	if err != nil {
		return DirectoryVolume{}, err
	}
	if !os.SameFile(info, openedInfo) {
		return DirectoryVolume{}, os.ErrPermission
	}
	return volume, nil
}
