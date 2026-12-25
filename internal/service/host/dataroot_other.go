//go:build !windows && !unix

package host

import (
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/host"
)

func suggestedDataRoot(d host.Drive, _ []host.Drive) string {
	if d.Root == "" {
		return ""
	}
	return filepath.Join(d.Root, "reims-go-data")
}

func dataRootExternal(string) bool { return false }

func isSystemVolume(string) bool { return false }

func dataRootSuggestionWritable(dir string) bool {
	return CheckWritable(existingAncestor(dir)) == nil
}
