package reclaim

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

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

// LaunchVerifiedWails is the only exception for the protected reims-go.exe.
// It never accepts command-line arguments or generic denylisted applications.
func LaunchVerifiedWails(exePath, expectedSHA256 string) (uint32, error) {
	if !filepath.IsAbs(exePath) || filepath.Clean(exePath) != exePath || !strings.EqualFold(filepath.Base(exePath), "reims-go.exe") ||
		!IsValidSHA256Hex(expectedSHA256) {
		return 0, fmt.Errorf("%w: expected absolute Wails .exe path and 64-hex digest", ErrUnauthorizedRelaunch)
	}
	return launchWails(exePath, expectedSHA256)
}
