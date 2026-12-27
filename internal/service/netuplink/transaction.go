package netuplink

import (
	"context"
	"errors"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

// Transaction switches a stopped or bridged VM's network in two halves.
type Transaction struct {
	PrepareHost, CommitConfig, RollbackConfig, RollbackHost func() error
}

// Rollback 保证取消创建或操作超时后，恢复命令仍有独立且有界的执行时间。
func Rollback(ctx context.Context, restore func(context.Context) error) func() error {
	return func() error {
		recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		return restore(recoveryCtx)
	}
}

// RunTransaction：通道准备失败时不触碰虚拟机配置；提交失败时恢复配置和原通道。
func RunTransaction(change Transaction) (restored bool, err error) {
	if err := change.PrepareHost(); err != nil {
		if restoreErr := change.RollbackHost(); restoreErr != nil {
			return false, networkmsg.Error("host_rollback", errors.Join(err, restoreErr))
		}
		return true, networkmsg.Error("switch_unchanged", err)
	}
	if err := change.CommitConfig(); err != nil {
		configErr := change.RollbackConfig()
		hostErr := change.RollbackHost()
		if configErr != nil || hostErr != nil {
			return false, errors.Join(err, configErr, hostErr)
		}
		return true, networkmsg.Error("switch_rolled_back", err)
	}
	return false, nil
}
