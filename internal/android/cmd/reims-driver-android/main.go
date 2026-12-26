// Standalone L3 Sidecar executable wrapping internal/android/androiddriver for
// Reims-Go plugin hosting (zero QEMU, WHP reims-vmm backend).
package main

import (
	"flag"
	"fmt"
	"os"

	"strings"

	"github.com/Nwflower/reims-go/internal/android/androiddriver"
	"github.com/Nwflower/reims-go/internal/linux/sidecarbridge"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "android sidecar exited with error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	vmmExe := flag.String("vmm-exe", "", "explicit path to reims-vmm.exe")
	return sidecarbridge.Run(func(id string, pluginID, dataRoot func() string) sidecarbridge.ManagedDriver {
		return androiddriver.Options{DriverID: id, DriverIDFunc: pluginID, DataRoot: dataRoot, VMMPath: strings.TrimSpace(*vmmExe)}.NewDriver()
	})
}
