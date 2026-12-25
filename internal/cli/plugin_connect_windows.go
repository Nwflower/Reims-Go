//go:build windows

package cli

import (
	"context"
	"fmt"
	"net"

	"github.com/Nwflower/reims-go/internal/control"
)

func dialPluginControl(ctx context.Context, dataRoot string) (net.Conn, error) {
	conn, err := control.Dial(ctx)
	if err == nil {
		return conn, nil
	}
	if startErr := spawnWindowWithDataRoot([]string{"--background"}, dataRoot); startErr != nil {
		return nil, fmt.Errorf("connect to Reims-Go desktop: %w", startErr)
	}
	conn, err = waitForPluginControl(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to Reims-Go desktop: %w", err)
	}
	return conn, nil
}
