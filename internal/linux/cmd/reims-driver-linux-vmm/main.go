// Standalone L3 Sidecar executable wrapping internal/linux/vmmdriver for
// Reims-Go plugin hosting (D3, D6, D7).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/linux/sidecarbridge"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "linux-vmm sidecar exited with error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	var driverID string
	var dataRoot string
	var vmmExe string
	flag.StringVar(&driverID, "driver-id", "", "override guest driver ID (defaults to plugin/initialize pluginId)")
	flag.StringVar(&dataRoot, "data-root", "", "override Reims-Go data root (defaults to host appDataRoot)")
	flag.StringVar(&vmmExe, "vmm-exe", "", "explicit path to reims-vmm.exe")
	flag.Parse()

	srv := pluginsdk.New()
	resolveDataRoot := func() string {
		return sidecarbridge.ResolveDataRoot(dataRoot, srv.InitInfo())
	}

	drv := vmmdriver.Options{
		DriverID:     strings.TrimSpace(driverID),
		DriverIDFunc: func() string { return srv.InitInfo().PluginID },
		DataRoot:     resolveDataRoot,
		VMMPath:      strings.TrimSpace(vmmExe),
	}.NewDriver()
	defer drv.Close()

	sidecarbridge.Register(srv, drv)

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
