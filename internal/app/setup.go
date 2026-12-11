package app

// First launch: the user picks the data folder before anything else is written
// (runtimes, VMs, installers and caches all live under it).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	hostsvc "github.com/Nwflower/reims-go/internal/service/host"
	"github.com/Nwflower/reims-go/internal/version"
)

// DataRootChoice is a suggested data folder on one drive.
type DataRootChoice = hostsvc.DataRootChoice

// DataRootCheck describes a folder the user is about to choose.
type DataRootCheck = hostsvc.DataRootCheck

// SuggestDataRoots offers <drive>\Data\reims-go on each fixed drive, the
// non-system drive with the most free space first.
func (a *App) SuggestDataRoots() []DataRootChoice {
	return hostsvc.SuggestDataRoots()
}

// CheckDataRoot reports free space and whether dir already holds reims-go data.
func (a *App) CheckDataRoot(dir string) DataRootCheck {
	a.mu.Lock()
	loc := a.cfg.Locale
	a.mu.Unlock()
	return hostsvc.CheckDataRoot(dir, loc)
}

// CompleteSetup makes dir the data folder: creates its layout, keeps an
// existing reims-go config there (its runtimes and VMs), records the choice for
// the next launch and leaves first-launch setup.
func (a *App) CompleteSetup(dir string) error {
	if err := func() error {
		a.selectionMu.Lock()
		defer a.selectionMu.Unlock()
		a.configMu.Lock()
		defer a.configMu.Unlock()
		a.mu.Lock()
		locale := a.cfg.Locale
		a.mu.Unlock()
		dir = filepath.Clean(strings.TrimSpace(dir))
		if err := hostsvc.ValidateDataRoot(dir, locale); err != nil {
			return err
		}
		// Check the folder before writing anything into it: one written by a
		// newer release, or with a damaged version record, is refused untouched.
		if st := dataroot.Open(dir, version.Version); st.ReadOnly {
			return dataroot.Error(i18n.EffectiveLocale(locale), st)
		}

		cfgPath := filepath.Join(dir, "reims-go.json")
		_, existingCfgErr := os.Stat(cfgPath)
		cfg, err := config.Load(cfgPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", cfgPath, err)
		}
		recordedOldRoot := ""
		if existingCfgErr == nil {
			recordedOldRoot = cfg.DataRoot
		}
		cfg.DataRoot = dir
		if existingCfgErr != nil {
			cfg.Locale = locale // a new folder keeps the language picked on this screen
		}
		if err := cfg.EnsureDirs(); err != nil {
			return err
		}
		if err := hostsvc.CheckWritable(dir); err != nil {
			return err
		}
		if err := rt.SavePreferences(cfg); err != nil {
			return err
		}
		if err := config.SaveLocation(dir); err != nil {
			return err
		}
		// A folder created just now gets its version stamp here.
		st := dataroot.Open(dir, version.Version)
		a.mu.Lock()
		a.cfg = cfg
		a.syncGitHubMirrorLocked()
		a.needsSetup = false
		a.root = st
		a.shell.dataRootGen++
		a.bumpControlGenLocked()
		a.shell.pluginsReloading = true
		a.syncClipboardStagingLocked()
		a.mu.Unlock()
		a.logDataRoot(st)
		if st.Writable() {
			a.relocateRegisteredVMs(dir, recordedOldRoot)
		}
		a.resetDataRootCaches()
		return nil
	}(); err != nil {
		return err
	}
	// Nothing touching the data folder ran before setup (startup), so plugins
	// start now outside selectionMu and configMu.
	a.reloadPlugins()
	a.wakePoll()
	a.emitStateChanged()
	return nil
}
