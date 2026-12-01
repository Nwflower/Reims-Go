package app

import "github.com/Nwflower/reims-go/internal/driver"

func vmInfoString(vm driver.VMInfo, key string) string {
	if vm.DriverData == nil {
		return ""
	}
	value, _ := vm.DriverData[key].(string)
	return value
}

func vmInfoBool(vm driver.VMInfo, key string) bool {
	if vm.DriverData == nil {
		return false
	}
	value, _ := vm.DriverData[key].(bool)
	return value
}
