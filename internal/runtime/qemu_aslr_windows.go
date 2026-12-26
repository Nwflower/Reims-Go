package runtime

import (
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
)

// The elevated helper runs before application setup, so both processes must
// install the same layout policy during package initialization.
func init() {
	host.RegisterBundledQEMUDir(isBundledQEMUDir)
}

func isBundledQEMUDir(rel string) bool {
	id, child, ok := strings.Cut(filepath.ToSlash(rel), "/")
	return ok && releasePrefix(strings.ToLower(id)) != "" && strings.EqualFold(child, "compat/wire2")
}
