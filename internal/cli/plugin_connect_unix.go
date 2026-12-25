//go:build unix

package cli

import (
	"context"
	"fmt"
	"net"

	"github.com/Nwflower/reims-go/internal/control"
)

func dialPluginControl(ctx context.Context, _ string) (net.Conn, error) {
	conn, err := control.Dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to Reims-Go desktop (start Reims-Go first): %w", err)
	}
	return conn, nil
}
