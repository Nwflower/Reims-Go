//go:build windows

package networkbridge

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

func readInterfaceStack() ([]interfaceStackRow, error) {
	var table *struct {
		Count uint32
		Rows  [1]interfaceStackRow
	}
	code, _, _ := windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetIfStackTable").Call(uintptr(unsafe.Pointer(&table)))
	if code != 0 {
		return nil, fmt.Errorf("读取 Windows 接口堆栈：%w", windows.Errno(code))
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	if table.Count > 1<<20 {
		return nil, fmt.Errorf("Windows 接口堆栈数量异常")
	}
	return append([]interfaceStackRow(nil), unsafe.Slice(&table.Rows[0], int(table.Count))...), nil
}

func bridgePortsLinked(bridge, tap, uplink Adapter) (bool, bool, error) {
	rows, err := readInterfaceStack()
	if err != nil {
		return false, false, err
	}
	return stackHasPath(rows, uint32(tap.Index), uint32(bridge.Index)), stackHasPath(rows, uint32(uplink.Index), uint32(bridge.Index)), nil
}
