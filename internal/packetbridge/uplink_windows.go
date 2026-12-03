//go:build windows

package packetbridge

import (
	"net"
	"syscall"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/windows"
)

type ifStackRow struct {
	Higher uint32
	Lower  uint32
}

func readInterfaceRow(index int) (*mibIfRow2, error) {
	if index <= 0 {
		return nil, networkmsg.Error("adapter_missing", nil)
	}
	row := &mibIfRow2{InterfaceIndex: uint32(index)}
	code, _, _ := getIfEntry2.Call(uintptr(unsafe.Pointer(row)))
	if code != 0 {
		return nil, networkmsg.Error("adapter_missing", syscall.Errno(code))
	}
	return row, nil
}

func readInterfaceStack() ([]ifStackRow, error) {
	var table *struct {
		Count uint32
		Rows  [1]ifStackRow
	}
	code, _, _ := iphlpapiDLL.NewProc("GetIfStackTable").Call(uintptr(unsafe.Pointer(&table)))
	if code == uintptr(windows.ERROR_NOT_FOUND) {
		return nil, nil
	}
	if code != 0 {
		return nil, networkmsg.Error("wmi_query", syscall.Errno(code), "name", "GetIfStackTable")
	}
	defer freeMibTable.Call(uintptr(unsafe.Pointer(table)))
	return append([]ifStackRow(nil), unsafe.Slice(&table.Rows[0], table.Count)...), nil
}

// selectStackInterface 只沿所选出口的上层接口查找，不按名称、相同 MAC 或默认路由猜测交换机。
func selectStackInterface(index int, interfaces []net.Interface, stack []ifStackRow) (*net.Interface, error) {
	byIndex := make(map[int]*net.Interface, len(interfaces))
	for i := range interfaces {
		iface := &interfaces[i]
		if iface.Flags&net.FlagUp != 0 && iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) == 0 && len(iface.HardwareAddr) == 6 {
			byIndex[iface.Index] = iface
		}
	}
	upper := make(map[int][]int)
	for _, row := range stack {
		upper[int(row.Lower)] = append(upper[int(row.Lower)], int(row.Higher))
	}
	visited := map[int]bool{index: true}
	queue := []int{index}
	var selected *net.Interface
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, next := range upper[current] {
			if next == 0 || visited[next] {
				continue
			}
			visited[next] = true
			if iface := byIndex[next]; iface != nil {
				if selected != nil {
					return nil, networkmsg.Error("adapter_ambiguous", nil)
				}
				selected = iface
				continue
			}
			queue = append(queue, next)
		}
	}
	return selected, nil
}

func resolveInterface(guid string, index int) (*adapterInterface, error) {
	expected, err := windows.GUIDFromString(guid)
	if err != nil {
		return nil, networkmsg.Error("adapter_guid_invalid", err)
	}
	row, err := readInterfaceRow(index)
	if err != nil {
		return nil, err
	}
	if row.InterfaceGuid != expected || row.PhysicalAddressLength != 6 {
		return nil, networkmsg.Error("adapter_missing", nil)
	}
	if row.OperStatus != ifOperStatusUp {
		return nil, networkmsg.Error("uplink_down", nil)
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, networkmsg.Error("adapter_missing", err)
	}
	for i := range interfaces {
		if interfaces[i].Index == index {
			return &adapterInterface{Interface: &interfaces[i], captureGUID: row.InterfaceGuid.String()}, nil
		}
	}
	// Hyper-V 接管 TCP/IP 后，Go 的 IP 接口枚举不再包含物理网卡。
	// Win32 接口栈仍保留物理网卡、交换机和管理虚拟网卡之间的完整关联。
	stack, err := readInterfaceStack()
	if err != nil {
		return nil, err
	}
	iface, err := selectStackInterface(index, interfaces, stack)
	if err != nil {
		return nil, err
	}
	if iface != nil {
		ipRow, err := readInterfaceRow(iface.Index)
		if err != nil {
			return nil, err
		}
		return &adapterInterface{Interface: iface, captureGUID: ipRow.InterfaceGuid.String()}, nil
	}
	// 专供客体使用的物理出口可以不绑定宿主 TCP/IP，二层桥接仍然可用。
	iface = &net.Interface{
		Index: index, Name: windows.UTF16ToString(row.Alias[:]), MTU: int(row.Mtu),
		HardwareAddr: append(net.HardwareAddr(nil), row.PhysicalAddress[:6]...),
		Flags:        net.FlagUp | net.FlagRunning | net.FlagBroadcast | net.FlagMulticast,
	}
	return &adapterInterface{Interface: iface, captureGUID: row.InterfaceGuid.String()}, nil
}
