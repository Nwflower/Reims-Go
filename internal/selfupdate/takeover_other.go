//go:build !windows

package selfupdate

func LockDesktopStartup(string) (func(), error) { return func() {}, nil }

func Takeover(uint32, []string, func() uint32) (bool, error) { return false, nil }

func ReportTakeoverError(error) {}
