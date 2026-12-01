//go:build windows

package networkbridge

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// installTapDevice 仅为新设备安装已入库驱动，不按硬件 ID 批量更新已有 TAP。
func installTapDevice() (err error) {
	class := windows.GUID{Data1: 0x4d36e972, Data2: 0xe325, Data3: 0x11ce, Data4: [8]byte{0xbf, 0xc1, 0x08, 0, 0x2b, 0xe1, 3, 0x18}}
	set, err := windows.SetupDiCreateDeviceInfoListEx(&class, 0, "")
	if err != nil {
		return fmt.Errorf("创建 TAP 设备列表：%w", err)
	}
	defer windows.SetupDiDestroyDeviceInfoList(set)
	device, err := windows.SetupDiCreateDeviceInfo(set, "Net", &class, "Reims TAP", 0, windows.DICD_GENERATE_ID)
	if err != nil {
		return fmt.Errorf("创建 TAP 设备节点：%w", err)
	}
	hardware := append(windows.StringToUTF16("tap0901"), 0)
	if err = windows.SetupDiSetDeviceRegistryProperty(set, device, windows.SPDRP_HARDWAREID, unsafe.Slice((*byte)(unsafe.Pointer(&hardware[0])), len(hardware)*2)); err != nil {
		return err
	}
	if err = windows.SetupDiCallClassInstaller(windows.DIF_REGISTERDEVICE, set, device); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			var reboot uint32
			_, _, _ = windows.NewLazySystemDLL("newdev.dll").NewProc("DiUninstallDevice").Call(0, uintptr(set), uintptr(unsafe.Pointer(device)), 0, uintptr(unsafe.Pointer(&reboot)))
		}
	}()
	var reboot uint32
	ok, _, callErr := windows.NewLazySystemDLL("newdev.dll").NewProc("DiInstallDevice").Call(0, uintptr(set), uintptr(unsafe.Pointer(device)), 0, 0, uintptr(unsafe.Pointer(&reboot)))
	if ok == 0 {
		return fmt.Errorf("安装独立 TAP 设备：%w", callErr)
	}
	if reboot != 0 {
		return fmt.Errorf("新增 TAP 设备需要 Windows 重启，已撤销本次新增设备")
	}
	return nil
}
