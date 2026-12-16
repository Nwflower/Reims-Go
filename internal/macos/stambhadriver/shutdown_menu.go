package stambhadriver

import (
	"context"

	"github.com/Nwflower/reims-go/internal/macos/loginshutdown"
	"github.com/Nwflower/reims-go/internal/qmp"
)

// The login window handles its power menu even when it ignores the SMC
// power-button shortcut. Delegate to the shared loginshutdown helper.
func (d *StambhaDriver) requestLoginWindowShutdown(ctx context.Context, conn *qmp.Conn) (bool, error) {
	return loginshutdown.Request(ctx, conn, d.images, "reims-arm-shutdown-")
}
