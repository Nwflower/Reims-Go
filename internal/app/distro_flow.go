package app

import "github.com/Nwflower/reims-go/internal/distro"

// ListDistributions returns the built-in read-only metadata catalog of
// official upstream Linux distributions.
func (a *App) ListDistributions() []distro.Distribution {
	return distro.BuiltinCatalog()
}
