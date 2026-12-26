//go:build !darwin

package cli

import (
	"context"
	"errors"
	"flag"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func printAppleUsage(i18n.Locale) {}

func printAppleVirtualizationStatus(i18n.Locale, *host.AppleVirtualizationStatus) {}

func createAppleVM(context.Context, *config.Config, string, string, string, string, int, string, string, bool, *flag.FlagSet) error {
	return errors.New("Apple virtualization requires Apple silicon macOS")
}
