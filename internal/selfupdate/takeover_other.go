//go:build !windows

package selfupdate

import "github.com/Nwflower/reims-go/internal/corectl"

// Non-Windows builds do not replace desktop executables.
var ErrUpdateBlockedByNativeSession = corectl.ErrUpdateBlockedByNativeSession

func LockDesktopStartup(string) (func(), error) { return func() {}, nil }

func Takeover(uint32, []string, func() uint32) (bool, error) { return false, nil }

func ReportTakeoverError(error) {}
