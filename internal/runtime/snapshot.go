package runtime

import (
	"errors"

	"github.com/Nwflower/reims-go/internal/config"
)

// Snapshot is a request-local, read-only view. Active includes the implicit
// single-install fallback, which need not have an explicit Active flag.
type Snapshot struct {
	Installed []Installed
	Active    *Installed
}

// LoadSnapshot scans once, using the same selection for the list and resolution.
// No selection is a valid snapshot with nil Active. Verification errors retain
// Installed so the caller can still display and repair the offending package.
func LoadSnapshot(cfg *config.Config) (Snapshot, error) {
	return loadSnapshot(cfg, readManifest)
}

func loadSnapshot(cfg *config.Config, read func(string) (Manifest, error)) (Snapshot, error) {
	state, _ := LoadMultiKindState(cfg)
	all, err := scanInstalled(cfg, nil, state, read)
	if err != nil {
		return Snapshot{}, err
	}
	active, err := resolveInstalled(cfg, state, all, DefaultKind, false)
	if errors.Is(err, ErrNoActiveRuntime) {
		err = nil
	}
	return Snapshot{Installed: all, Active: active}, err
}
