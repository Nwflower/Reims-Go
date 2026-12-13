//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"context"
	"fmt"
	"time"
)

// RepairElevated puts back what sessions that were ended by force left behind,
// through the administrator's confirmation, and waits for it to finish.
func RepairElevated(ctx context.Context) error {
	helper, err := runElevatedHidden(selfExe(), []string{HelperCommand, "recover"})
	if err != nil {
		return err
	}
	defer helper.close()
	for {
		if ended, code := helper.exited(); ended {
			if code != ExitOK {
				return fmt.Errorf("usb: the repair ended with %d", code)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
