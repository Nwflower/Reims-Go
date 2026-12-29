//go:build !windows

package vm

// DirWatcher leaves inventory discovery to the normal poll on other hosts.
type DirWatcher struct{ Wake func() }

func (*DirWatcher) Refresh(func() bool, func() string) {}
func (*DirWatcher) SetDirs([]string)                   {}
func (*DirWatcher) Pause()                             {}
func (*DirWatcher) Close()                             {}
func (*DirWatcher) Active() bool                       { return false }
func (*DirWatcher) FullCoverage() bool                 { return false }
