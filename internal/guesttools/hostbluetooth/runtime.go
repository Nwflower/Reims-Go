// Package hostbluetooth connects the Guest Tools API to the portable runtime's Windows backend.
package hostbluetooth

import (
	"context"
	"errors"
	"os/exec"

	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
)

// Run invokes a Bluetooth operation through the active runtime. Older runtimes
// are detected before a guest request can perform any action.
func Run(ctx context.Context, binary string, env []string, action, id string) ([]byte, error) {
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, args...)
		host.HideConsole(cmd)
		cmd.Env = env
		return cmd
	}
	if err := command("bluetooth", "--help").Run(); err != nil {
		return nil, errors.Join(guesttools.ErrHostBluetoothUnavailable, err)
	}
	if action == "pair" {
		return command("bluetooth", "pair", "--", id).Output()
	}
	return command("bluetooth", "scan").Output()
}
