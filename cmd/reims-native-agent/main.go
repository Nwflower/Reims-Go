// Command reims-native-agent runs the shared, WebView-free host CLI.
package main

import (
	"fmt"
	"os"

	"github.com/Nwflower/reims-go/internal/hostcli"
)

func main() {
	if err := hostcli.Run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "reims-native-agent: %v\n", err)
		os.Exit(1)
	}
}
