//go:build windows

package host

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
)

func suggestedDataRoot(d host.Drive, _ []host.Drive) string {
	if d.Root == "" {
		return ""
	}
	return filepath.Join(d.Root, "Data", "reims-go")
}

func dataRootExternal(dir string) bool {
	vol := strings.ToUpper(filepath.VolumeName(dir))
	for _, d := range host.ListDrives() {
		if len(d.Root) >= 2 && strings.EqualFold(d.Root[:2], vol) {
			return d.External
		}
	}
	return false
}

func isSystemVolume(dir string) bool {
	sys := os.Getenv("SystemDrive")
	vol := filepath.VolumeName(dir)
	return sys != "" && vol != "" && strings.EqualFold(sys, vol)
}

func dataRootSuggestionWritable(dir string) bool {
	return CheckWritable(existingAncestor(dir)) == nil
}
