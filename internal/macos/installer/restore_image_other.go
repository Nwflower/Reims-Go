//go:build !darwin

package installer

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/config"
)

// RestoreKind is the installer task/cache kind for Apple Silicon guests.
const RestoreKind = "ipsw"

// RestoreDir keeps native images separate from reims-ctl installers.
func RestoreDir(cfg *config.Config) string { return filepath.Join(cfg.ImagesDir(), "apple-restore") }

func LatestRestore(context.Context) (Release, error) { return Release{}, errors.ErrUnsupported }

type RestoreCache struct{ Dir string }

func (RestoreCache) List() ([]Cached, error) { return nil, nil }

func (RestoreCache) Delete(context.Context, string) error { return errors.ErrUnsupported }

func (RestoreCache) Download(context.Context, Release, func(Update)) (*Result, error) {
	return nil, errors.ErrUnsupported
}
