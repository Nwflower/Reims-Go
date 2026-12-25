//go:build unix

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/control"
)

func pluginConnect(args []string, _ string) error {
	if len(args) != 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return errors.New("usage: reims-go plugin connect <plugin-id> <channel>")
	}
	pluginID, channel := strings.TrimSpace(args[0]), strings.TrimSpace(args[1])
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	conn, err := control.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connect to Reims-Go desktop (start Reims-Go first): %w", err)
	}
	return runPluginConnect(ctx, conn, os.Stdin, os.Stdout, os.Stderr, pluginID, channel)
}
