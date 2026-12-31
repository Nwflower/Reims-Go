// Package hostbluetooth connects the Guest Tools API to the portable runtime's Windows backend.
package hostbluetooth

import (
	"context"
	"errors"
	"os/exec"

	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/helpprobe"
)

var bluetoothProbe = helpprobe.New("bluetooth", "scan", host.RunHidden)

// Run invokes a Bluetooth operation through the selected runtime.
func Run(ctx context.Context, binary string, env []string, action, id string) ([]byte, error) {
	supported, err := bluetoothProbe.CheckContext(ctx, binary, env)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return nil, err
	}
	if err != nil || !supported {
		return nil, errors.Join(guesttools.ErrHostBluetoothUnavailable, err)
	}
	args := []string{"bluetooth", "scan"}
	if action == "pair" {
		args = []string{"bluetooth", "pair", "--", id}
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	host.HideConsole(cmd)
	cmd.Env = env
	return cmd.Output()
}
