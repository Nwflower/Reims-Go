// Standalone L3 Sidecar executable wrapping internal/android/androiddriver for
// Reims-Go plugin hosting (zero QEMU, WHP reims-vmm backend).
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

	"github.com/Nwflower/reims-go/internal/android/androiddriver"
	"github.com/Nwflower/reims-go/internal/linux/sidecarbridge"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func main() {
	var driverID string
	var dataRoot string
	var vmmExe string
	flag.StringVar(&driverID, "driver-id", androiddriver.DriverID, "guest driver ID")
	flag.StringVar(&dataRoot, "data-root", "", "override Reims-Go data root")
	flag.StringVar(&vmmExe, "vmm-exe", "", "explicit path to reims-vmm.exe")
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

	drv := androiddriver.Options{
		DriverID: strings.TrimSpace(driverID),
		DataRoot: resolveDataRoot,
		VMMPath:  strings.TrimSpace(vmmExe),
	}.NewDriver()
	defer drv.Close()

	sidecarbridge.Register(srv, drv)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Serve(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "android sidecar exited with error: %v\n", err)
		os.Exit(1)
	}
}
