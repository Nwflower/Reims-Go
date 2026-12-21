// Standalone L3 Sidecar executable wrapping internal/linux/wsldriver for
// Reims-Go plugin hosting (D3, D6, D7).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/linux/sidecarbridge"
	"github.com/Nwflower/reims-go/internal/linux/wsldriver"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func main() {
	var driverID string
	var dataRoot string
	flag.StringVar(&driverID, "driver-id", "", "override driver ID (defaults to plugin/initialize pluginId)")
	flag.StringVar(&dataRoot, "data-root", "", "override Reims-Go data root (defaults to parent of plugin dataDir)")
	flag.Parse()

	srv := pluginsdk.New()
	resolveDataRoot := func() string {
		if v := strings.TrimSpace(dataRoot); v != "" {
			return v
		}
		if v := strings.TrimSpace(os.Getenv("REIMS_DATA_ROOT")); v != "" {
			return v
		}
		if d := strings.TrimSpace(srv.InitInfo().DataDir); d != "" {
			return filepath.Clean(d)
		}
		return ""
	}

	drv := wsldriver.Options{
		DriverID: strings.TrimSpace(driverID),
		DataRoot: resolveDataRoot,
	}.NewDriver()
	defer drv.Close()

	sidecarbridge.Register(srv, drv)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Serve(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "wsl sidecar exited with error: %v\n", err)
		os.Exit(1)
	}
}
