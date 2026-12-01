package app

import (
	"errors"
	"fmt"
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
			return false, errors.Join(err, fmt.Errorf("宿主回滚未完成：%w", restoreErr))
		}
		return true, fmt.Errorf("网络切换失败，虚拟机配置保持原值：%w", err)
	}
	if err := change.commitConfig(); err != nil {
		configErr := change.rollbackConfig()
		hostErr := change.rollbackHost()
		if configErr != nil || hostErr != nil {
			return false, errors.Join(err, configErr, hostErr)
		}
		return true, fmt.Errorf("网络切换失败，已恢复原配置和宿主网络：%w", err)
	}
	return false, nil
}
