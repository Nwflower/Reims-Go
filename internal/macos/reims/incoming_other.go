//go:build !windows

package reims

import (
	"context"
	"errors"
	"io"

	"github.com/Nwflower/reims-go/internal/qmp"
)

// The Intel suspend runtime needs WHPX and Windows process jobs. Native
// Apple VMs use their own driver and never create a legacy resume journal.
func (c *Client) recoverForInspection(string) {}

func restoreLegacyConfig(string) error { return nil }

func ControlSockets(dir, name, tmp string) []string {
	return []string{qmp.SocketPathForVM(dir, name, tmp), qmp.SocketPath(dir)}
}

func (c *Client) SnapshotEndpoint(VMDetail, uint32) (qmp.VMEndpoint, error) {
	return qmp.VMEndpoint{}, errors.ErrUnsupported
}

func (c *Client) StartIncoming(context.Context, VMDetail, string, IncomingSupport, SuspendFiles, io.Writer, io.Writer) (*IncomingVM, error) {
	return nil, errors.ErrUnsupported
}

func (s SuspendFiles) VerifyOpenMedia(uint32) error { return errors.ErrUnsupported }
