// Standalone L3 Sidecar executable wrapping internal/linux/wsldriver for
// Reims-Go plugin hosting (D3, D6, D7).
package main

import (
	"fmt"
	"os"

	"github.com/Nwflower/reims-go/internal/linux/sidecarbridge"
	"github.com/Nwflower/reims-go/internal/linux/wsldriver"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "wsl sidecar exited with error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {

	return sidecarbridge.Run(func(id string, pluginID, dataRoot func() string) sidecarbridge.ManagedDriver {
		return wsldriver.Options{DriverID: id, DriverIDFunc: pluginID, DataRoot: dataRoot}.NewDriver()
	})
}
