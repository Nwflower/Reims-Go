package cli

import (
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
)

func canHandoffDataRoot(root string) bool {
	cfg, err := config.Load("")
	return err == nil && dataroot.SamePath(root, cfg.DataRoot)
}
