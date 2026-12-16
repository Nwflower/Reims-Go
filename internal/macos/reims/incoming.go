package reims

import (
	"context"
	"fmt"

	"github.com/Nwflower/reims-go/internal/qmp"
)

type IncomingVM struct {
	Target qmp.VMEndpoint
	PID    uint32
	Close  func()
	wait   func(context.Context) error
}

func (vm *IncomingVM) Quit(ctx context.Context, cause error) error {
	if err := qmp.QuitIncomingVM(ctx, vm.Target, cause); err != nil {
		return fmt.Errorf("clean up QEMU %d: %w", vm.PID, err)
	}
	return vm.wait(ctx)
}
