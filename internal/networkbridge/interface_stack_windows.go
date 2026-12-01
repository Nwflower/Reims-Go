//go:build windows

package networkbridge

import (
	"unsafe"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/windows"
)

func readInterfaceStack() ([]interfaceStackRow, error) {
	var table *struct {
		Count uint32
		Rows  [1]interfaceStackRow
	}
	code, _, _ := windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetIfStackTable").Call(uintptr(unsafe.Pointer(&table)))
	if code != 0 {
		return nil, networkmsg.Error("interface_stack_read", windows.Errno(code))
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	if table.Count > 1<<20 {
		return nil, networkmsg.Error("interface_stack_count", nil)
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
