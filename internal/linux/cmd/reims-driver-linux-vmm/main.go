// Standalone L3 Sidecar executable wrapping internal/linux/vmmdriver for
// Reims-Go plugin hosting (D3, D6, D7).
package main

import (
	"flag"
	"fmt"
	"os"

	"strings"

	"github.com/Nwflower/reims-go/internal/linux/sidecarbridge"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "linux-vmm sidecar exited with error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	vmmExe := flag.String("vmm-exe", "", "explicit path to reims-vmm.exe")
	return sidecarbridge.Run(func(id string, pluginID, dataRoot func() string) sidecarbridge.ManagedDriver {
		return vmmdriver.Options{DriverID: id, DriverIDFunc: pluginID, DataRoot: dataRoot, VMMPath: strings.TrimSpace(*vmmExe)}.NewDriver()
	})
}
