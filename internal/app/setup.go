package app

// First launch: the user picks the data folder before anything else is written
// (runtimes, VMs, installers and caches all live under it).

import hostsvc "github.com/Nwflower/reims-go/internal/service/host"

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
	return selectDataRoot(a, dir, nil, true)
}
