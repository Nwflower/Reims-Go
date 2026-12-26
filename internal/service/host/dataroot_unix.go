//go:build unix

package host

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/host"
	"golang.org/x/sys/unix"
)

func suggestedDataRoot(d host.Drive, drives []host.Drive) string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		homeMount := bestMountForPath(home, drives)
		if homeMount != "" {
			if filepath.Clean(d.Root) == filepath.Clean(homeMount) {
				return filepath.Join(home, "reims-go-data")
			}
		} else if d.System {
			return filepath.Join(home, "reims-go-data")
		}
	}
	if d.Root == "" {
		return ""
	}
	return filepath.Join(d.Root, "reims-go-data")
}

func bestMountForPath(path string, drives []host.Drive) string {
	best := ""
	for _, d := range drives {
		if pathOnMount(path, d.Root) && len(filepath.Clean(d.Root)) >= len(best) {
			best = filepath.Clean(d.Root)
		}
	}
	return best
}

func dataRootExternal(dir string) bool {
	best := ""
	external := false
	for _, d := range host.ListDrives() {
		if pathOnMount(dir, d.Root) && len(d.Root) >= len(best) {
			best = d.Root
			external = d.External
		}
	}
	return external
}

func pathOnMount(path, mount string) bool {
	if mount == "" {
		return false
	}
	cleanPath := filepath.Clean(path)
	cleanMount := filepath.Clean(mount)
	if cleanMount == string(filepath.Separator) {
		return filepath.IsAbs(cleanPath)
	}
	return cleanPath == cleanMount || strings.HasPrefix(cleanPath, cleanMount+string(filepath.Separator))
}

func isSystemVolume(dir string) bool {
	ancestor := existingAncestor(dir)
	var vol, root syscall.Stat_t
	if syscall.Stat(ancestor, &vol) != nil || syscall.Stat(string(filepath.Separator), &root) != nil {
		return false
	}
	return vol.Dev == root.Dev
}

func dataRootSuggestionWritable(dir string) bool {
	return unix.Access(existingAncestor(dir), unix.W_OK|unix.X_OK) == nil
}
