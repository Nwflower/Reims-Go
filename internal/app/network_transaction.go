package app

import (
	"errors"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

type networkTransaction struct {
	prepareHost    func() error
	commitConfig   func() error
	rollbackConfig func() error
	rollbackHost   func() error
}

// 宿主准备失败时不触碰虚拟机配置；提交失败时恢复配置和宿主网络。
func runNetworkTransaction(change networkTransaction) (restored bool, err error) {
	if err := change.prepareHost(); err != nil {
		if restoreErr := change.rollbackHost(); restoreErr != nil {
			return false, networkmsg.Error("host_rollback", errors.Join(err, restoreErr))
		}
		return true, networkmsg.Error("switch_unchanged", err)
	}
	if err := change.commitConfig(); err != nil {
		configErr := change.rollbackConfig()
		hostErr := change.rollbackHost()
		if configErr != nil || hostErr != nil {
			return false, errors.Join(err, configErr, hostErr)
		}
		return true, networkmsg.Error("switch_rolled_back", err)
	}
	return false, nil
}
