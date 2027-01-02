package reclaim

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
)

// TrustedLaunchRole selects a fixed entrypoint. The journal cannot supply argv.
type TrustedLaunchRole string

const (
	RoleDesktopDefault TrustedLaunchRole = "desktop"
	RoleDesktopUI      TrustedLaunchRole = "desktop-ui"
	RoleHostSupervisor TrustedLaunchRole = "host-supervisor"
	RoleWatchdog       TrustedLaunchRole = "watchdog"
	RoleRMBroker       TrustedLaunchRole = "rm-broker"
)

func (role TrustedLaunchRole) Arguments() ([]string, error) {
	switch role {
	case RoleDesktopDefault:
		return nil, nil
	case RoleDesktopUI:
		return []string{"--desktop-ui"}, nil
	case RoleHostSupervisor:
		return []string{"run"}, nil
	case RoleWatchdog:
		return []string{"watchdog-daemon"}, nil
	case RoleRMBroker:
		return []string{"rm-broker"}, nil
	default:
		return nil, fmt.Errorf("%w: unknown launch role %q", ErrUnauthorizedRelaunch, role)
	}
}

var desktopName = regexp.MustCompile(`(?i)^reims-go(-[a-z0-9][a-z0-9._+-]*)?\.exe$`)

// WailsLauncher supplies the supervisor and watchdog RelaunchWails callback.
// Both values must come from a trusted handoff, never a reclaim journal.
type WailsLauncher struct {
	ExePath        string
	ExpectedSHA256 string
}

func (w WailsLauncher) RelaunchWails(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := LaunchVerifiedWails(w.ExePath, w.ExpectedSHA256)
	return err
}

// LaunchVerifiedWails starts the desktop's default entrypoint.
func LaunchVerifiedWails(exePath, expectedSHA256 string) (uint32, error) {
	return LaunchTrustedRole(exePath, expectedSHA256, RoleDesktopDefault)
}

// ValidateDesktopPath is shared by handoff preflight and actual relaunch.
func ValidateDesktopPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !desktopName.MatchString(filepath.Base(path)) {
		return fmt.Errorf("%w: desktop must be an absolute reims-go.exe or reims-go-*.exe path: %q", ErrUnauthorizedRelaunch, path)
	}
	return nil
}

// LaunchTrustedRole accepts only a pinned desktop image and a known role.
func LaunchTrustedRole(exePath, expectedSHA256 string, role TrustedLaunchRole) (uint32, error) {
	args, err := role.Arguments()
	if err != nil {
		return 0, err
	}
	if err := ValidateDesktopPath(exePath); err != nil {
		return 0, err
	}
	if !IsValidSHA256Hex(expectedSHA256) {
		return 0, fmt.Errorf("%w: expected absolute Wails .exe path and 64-hex digest", ErrUnauthorizedRelaunch)
	}
	return launchWails(exePath, expectedSHA256, args)
}
