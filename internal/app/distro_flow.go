package app

import "github.com/Nwflower/reims-go/internal/distro"

// ListDistributions returns the built-in read-only metadata catalog of
// official upstream Linux distributions.
func (a *App) ListDistributions() []distro.Distribution {
	return distro.BuiltinCatalog()
}

// ListAndroidPortals returns the curated read-only directory of verified
// official upstream Android / OEM download portals (no third-party mirrors).
func (a *App) ListAndroidPortals() []distro.OfficialAndroidPortal {
	var inspector distro.AndroidMediaInspector
	return inspector.OfficialPortals()
}

// InspectAndroidMedia inspects a local Android ROM, ISO, OTA zip, payload.bin,
// Fastboot .tgz, boot.img, or sparse/raw image by binary signature.
func (a *App) InspectAndroidMedia(path string) (distro.AndroidMediaReport, error) {
	var inspector distro.AndroidMediaInspector
	return inspector.Inspect(path)
}
