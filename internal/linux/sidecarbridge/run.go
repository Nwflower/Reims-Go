package sidecarbridge

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

type ManagedDriver interface {
	driver.Driver
	Close()
}

// Run resolves plugin identity and data paths lazily after plugin/initialize.
// Register any driver-specific flags before calling Run.
func Run(newDriver func(id string, pluginID, dataRoot func() string) ManagedDriver) error {
	var driverID string
	var dataRoot string
	flag.StringVar(&driverID, "driver-id", "", "override guest driver ID (defaults to plugin/initialize pluginId)")
	flag.StringVar(&dataRoot, "data-root", "", "override Reims-Go data root (defaults to host appDataRoot)")
	flag.Parse()

	srv := pluginsdk.New()
	resolveDataRoot := func() string {
		return ResolveDataRoot(dataRoot, srv.InitInfo())
	}

	drv := newDriver(strings.TrimSpace(driverID), func() string { return srv.InitInfo().PluginID }, resolveDataRoot)
	defer drv.Close()

	Register(srv, drv)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = os.Stdin.Close()
	}()
	if err := srv.Serve(ctx); err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		return err
	}
	return nil
}
