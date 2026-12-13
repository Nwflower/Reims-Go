//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Windows' configuration manager (cfgmgr32), for one device and its children:
// present or not, started or not, its filter drivers, its children. Reading
// needs no rights; changing the filters needs an administrator.
var (
	modCfgMgr32 = windows.NewLazySystemDLL("cfgmgr32.dll")

	procCMLocateDevNode          = modCfgMgr32.NewProc("CM_Locate_DevNodeW")
	procCMGetDevNodeRegistryProp = modCfgMgr32.NewProc("CM_Get_DevNode_Registry_PropertyW")
	procCMSetDevNodeRegistryProp = modCfgMgr32.NewProc("CM_Set_DevNode_Registry_PropertyW")
	procCMGetDevNodeStatus       = modCfgMgr32.NewProc("CM_Get_DevNode_Status")
	procCMGetChild               = modCfgMgr32.NewProc("CM_Get_Child")
	procCMGetSibling             = modCfgMgr32.NewProc("CM_Get_Sibling")
	procCMGetDeviceID            = modCfgMgr32.NewProc("CM_Get_Device_IDW")
	procCMGetDeviceIDListSize    = modCfgMgr32.NewProc("CM_Get_Device_ID_List_SizeW")
	procCMGetDeviceIDList        = modCfgMgr32.NewProc("CM_Get_Device_ID_ListW")
	procCMGetDevNodeProperty     = modCfgMgr32.NewProc("CM_Get_DevNode_PropertyW")
)

const (
	cmDrpDeviceDesc       = 0x01
	cmDrpService          = 0x05
	cmDrpClass            = 0x08
	cmDrpConfigFlags      = 0x0b
	cmDrpUpperFilters     = 0x12
	cmDrpLowerFilters     = 0x13
	crSuccess             = 0x00
	crBufferSmall         = 0x1a
	crNoSuchValue         = 0x25
	dnStarted             = 0x08
	cmProbDisabled        = 22
	cmLocatePhantom       = 0x01
	cmListByEnumerator    = 0x01
	cmListPresent         = 0x100
	devPropTypeString     = 0x12
	devPropTypeStringList = 0x2012
	devPropTypeUint32     = 0x07
	devPropTypeFiletime   = 0x10
)

// devPropKey is a DEVPROPKEY: a format GUID and a property id.
type devPropKey struct {
	fmtid windows.GUID
	pid   uint32
}

func guidOf(s string) windows.GUID {
	g, err := windows.GUIDFromString("{" + s + "}")
	if err != nil {
		panic("usb: bad DEVPROPKEY GUID " + s)
	}
	return g
}

var (
	devPropBase         = guidOf("a45c254e-df1c-4efd-8020-67d146a850e0")
	propDeviceDesc      = devPropKey{devPropBase, 2}
	propCompatibleIDs   = devPropKey{devPropBase, 4}
	propService         = devPropKey{devPropBase, 6}
	propClass           = devPropKey{devPropBase, 9}
	propManufacturer    = devPropKey{devPropBase, 13}
	propFriendlyName    = devPropKey{devPropBase, 14}
	propCapabilities    = devPropKey{devPropBase, 17}
	propLocationPaths   = devPropKey{devPropBase, 37}
	propBusReportedDesc = devPropKey{guidOf("540b947e-8b40-45bc-a8a2-6a0b894cbda2"), 4}
	propLastArrivalDate = devPropKey{guidOf("83da6326-97a6-4088-9453-a1923f573b29"), 102}
)

// devtreeLocate finds one device by its instance ID.
func devtreeLocate(id string, phantom bool) (uint32, bool) {
	p, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return 0, false
	}
	flags := uintptr(0)
	if phantom {
		flags = cmLocatePhantom
	}
	var node uint32
	rc, _, _ := procCMLocateDevNode.Call(uintptr(unsafe.Pointer(&node)), uintptr(unsafe.Pointer(p)), flags)
	return node, rc == crSuccess
}

// devtreePresent reports whether Windows has the device now.
func devtreePresent(id string) bool {
	_, ok := devtreeLocate(id, false)
	return ok
}

// devtreeStarted reports whether the device's driver is running.
func devtreeStarted(id string) bool {
	node, ok := devtreeLocate(id, false)
	if !ok {
		return false
	}
	var status, problem uint32
	rc, _, _ := procCMGetDevNodeStatus.Call(uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&problem)), uintptr(node), 0)
	return rc == crSuccess && status&dnStarted != 0
}

// devtreeDisabled reports whether Windows has the device disabled.
func devtreeDisabled(id string) bool {
	node, ok := devtreeLocate(id, false)
	if !ok {
		return false
	}
	var status, problem uint32
	rc, _, _ := procCMGetDevNodeStatus.Call(uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&problem)), uintptr(node), 0)
	return rc == crSuccess && problem == cmProbDisabled
}

// devtreeStatus is a device's state for a log line.
func devtreeStatus(id string) string {
	node, ok := devtreeLocate(id, false)
	if !ok {
		return "not present"
	}
	var status, problem uint32
	if rc, _, _ := procCMGetDevNodeStatus.Call(uintptr(unsafe.Pointer(&status)), uintptr(unsafe.Pointer(&problem)), uintptr(node), 0); rc != crSuccess {
		return "unknown"
	}
	out := "not started"
	if status&dnStarted != 0 {
		out = "started"
	}
	if problem != 0 {
		out += fmt.Sprintf(", problem %d", problem)
	}
	return out
}

// devtreeRaw reads one registry property of a device.
func devtreeRaw(node uint32, property uint32) ([]byte, bool) {
	var length uint32
	var typ uint32
	rc, _, _ := procCMGetDevNodeRegistryProp.Call(uintptr(node), uintptr(property), uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&length)), 0)
	if rc == crNoSuchValue {
		return nil, false
	}
	if rc != crBufferSmall || length == 0 {
		return nil, false
	}
	data := make([]byte, length)
	rc, _, _ = procCMGetDevNodeRegistryProp.Call(uintptr(node), uintptr(property), uintptr(unsafe.Pointer(&typ)),
		uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&length)), 0)
	if rc != crSuccess {
		return nil, false
	}
	if int(length) > len(data) {
		length = uint32(len(data))
	}
	return data[:length], true
}

// devtreeText reads a string property of a device, present or phantom.
func devtreeText(id string, property uint32) string {
	node, ok := devtreeLocate(id, true)
	if !ok {
		return ""
	}
	data, ok := devtreeRaw(node, property)
	if !ok {
		return ""
	}
	return trimNul(decodeUTF16(data))
}

// devtreeDescription is what Windows calls the device.
func devtreeDescription(id string) string { return devtreeText(id, cmDrpDeviceDesc) }

// devtreeService is the driver Windows runs the device with.
func devtreeService(id string) string { return devtreeText(id, cmDrpService) }

// devtreeClass is Windows' device class of the device.
func devtreeClass(id string) string { return devtreeText(id, cmDrpClass) }

// devtreeFilters reads a device's UpperFilters or LowerFilters; empty where it
// has none. The device may be absent: its registry entry holds them.
func devtreeFilters(id string, upper bool) ([]string, error) {
	node, ok := devtreeLocate(id, true)
	if !ok {
		return nil, errors.New("usb: no such device")
	}
	property := uint32(cmDrpLowerFilters)
	if upper {
		property = cmDrpUpperFilters
	}
	data, ok := devtreeRaw(node, property)
	if !ok {
		return nil, nil
	}
	return splitNul(decodeUTF16(data)), nil
}

// devtreeSetFilters sets UpperFilters or LowerFilters (an administrator's
// right); none removes the value. It takes effect at the device's next start.
func devtreeSetFilters(id string, upper bool, filters []string) error {
	node, ok := devtreeLocate(id, true)
	if !ok {
		return errors.New("usb: no such device")
	}
	property := uint32(cmDrpLowerFilters)
	name := "LowerFilters"
	if upper {
		property = cmDrpUpperFilters
		name = "UpperFilters"
	}
	var rc uintptr
	if len(filters) == 0 {
		rc, _, _ = procCMSetDevNodeRegistryProp.Call(uintptr(node), uintptr(property), 0, 0, 0)
		if rc == crNoSuchValue {
			rc = crSuccess
		}
	} else {
		data := encodeUTF16Multi(filters)
		rc, _, _ = procCMSetDevNodeRegistryProp.Call(uintptr(node), uintptr(property),
			uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), 0)
	}
	if rc != crSuccess {
		return fmt.Errorf("usb: setting %s: error %d", name, rc)
	}
	return nil
}

// devtreeChildren is the instance IDs of a device's children: for a USB device,
// its functions or interfaces.
func devtreeChildren(id string) []string {
	node, ok := devtreeLocate(id, false)
	if !ok {
		return nil
	}
	var out []string
	var child uint32
	rc, _, _ := procCMGetChild.Call(uintptr(unsafe.Pointer(&child)), uintptr(node), 0)
	if rc != crSuccess {
		return nil
	}
	for {
		if childID := devtreeID(child); childID != "" {
			out = append(out, childID)
		}
		var sibling uint32
		rc, _, _ = procCMGetSibling.Call(uintptr(unsafe.Pointer(&sibling)), uintptr(child), 0)
		if rc != crSuccess {
			break
		}
		child = sibling
	}
	return out
}

func devtreeID(node uint32) string {
	buf := make([]uint16, 400)
	rc, _, _ := procCMGetDeviceID.Call(uintptr(node), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if rc != crSuccess {
		return ""
	}
	return trimNul(string(utf16.Decode(buf)))
}

// devtreeArrival is when Windows last saw the device arrive, in FILETIME ticks,
// or 0.
func devtreeArrival(id string) int64 {
	node, ok := devtreeLocate(id, false)
	if !ok {
		return 0
	}
	key := propLastArrivalDate
	value := make([]byte, 8)
	size := uint32(len(value))
	var typ uint32
	rc, _, _ := procCMGetDevNodeProperty.Call(uintptr(node), uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&value[0])), uintptr(unsafe.Pointer(&size)), 0)
	if rc != crSuccess || typ != devPropTypeFiletime || size != 8 {
		return 0
	}
	return int64(binary.LittleEndian.Uint64(value))
}

// devtreeMarkedDisabled reports whether ConfigFlags marks the device disabled;
// such a device starts disabled the next time it appears. Read from its
// registry entry, so that an absent device can be answered for.
func devtreeMarkedDisabled(id string) bool {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Enum\`+id, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	flags, _, err := key.GetIntegerValue("ConfigFlags")
	if err != nil {
		return false
	}
	return flags&1 != 0
}

// devtreeClearDisabledMark takes the disabled mark off a device that is not
// present (an administrator's right), so that it starts enabled when it appears
// again. A present device is enabled by pnputil instead.
func devtreeClearDisabledMark(id string) bool {
	if !devtreeMarkedDisabled(id) {
		return true
	}
	node, ok := devtreeLocate(id, true)
	if !ok {
		return false
	}
	data, ok := devtreeRaw(node, cmDrpConfigFlags)
	if !ok || len(data) != 4 {
		return false
	}
	flags := binary.LittleEndian.Uint32(data) &^ 1
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, flags)
	rc, _, _ := procCMSetDevNodeRegistryProp.Call(uintptr(node), uintptr(cmDrpConfigFlags),
		uintptr(unsafe.Pointer(&out[0])), uintptr(len(out)), 0)
	return rc == crSuccess && !devtreeMarkedDisabled(id)
}

// devtreeInstanceIDs lists the instance names of the present devices of one
// enumerator, such as "USB".
//
// CM_Get_Device_ID_ListW takes its filter as a REG_MULTI_SZ, so the one name is
// followed by two NULs. UTF16FromString refuses a NUL inside the string and adds
// the first terminator itself, so only the second one is appended here; writing
// the name as "USB\x00" instead makes UTF16FromString fail and this function
// answer nothing at all.
func devtreeInstanceIDs(enumerator string) []string {
	filter, err := windows.UTF16FromString(enumerator)
	if err != nil {
		return nil
	}
	filter = append(filter, 0)
	flags := uintptr(cmListByEnumerator | cmListPresent)
	for attempt := 0; attempt < 4; attempt++ {
		var length uint32
		rc, _, _ := procCMGetDeviceIDListSize.Call(uintptr(unsafe.Pointer(&length)), uintptr(unsafe.Pointer(&filter[0])), flags)
		if rc != crSuccess || length == 0 {
			return nil
		}
		buf := make([]uint16, length)
		rc, _, _ = procCMGetDeviceIDList.Call(uintptr(unsafe.Pointer(&filter[0])), uintptr(unsafe.Pointer(&buf[0])), uintptr(length), flags)
		// A device plugged in between the two calls makes the list longer than
		// the size asked for.
		if rc == crBufferSmall {
			continue
		}
		if rc != crSuccess {
			return nil
		}
		return splitNul(string(utf16.Decode(buf)))
	}
	return nil
}

// devtreeProperty reads one DEVPROPKEY of a device.
func devtreeProperty(node uint32, key devPropKey, expected uint32) ([]byte, bool) {
	var size uint32
	var typ uint32
	rc, _, _ := procCMGetDevNodeProperty.Call(uintptr(node), uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&typ)), 0, uintptr(unsafe.Pointer(&size)), 0)
	if rc != crBufferSmall || typ != expected || size == 0 || size > 1<<20 {
		return nil, false
	}
	data := make([]byte, size)
	rc, _, _ = procCMGetDevNodeProperty.Call(uintptr(node), uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&data[0])), uintptr(unsafe.Pointer(&size)), 0)
	if rc != crSuccess || typ != expected {
		return nil, false
	}
	if int(size) > len(data) {
		size = uint32(len(data))
	}
	return data[:size], true
}

func devtreeString(node uint32, key devPropKey) string {
	data, ok := devtreeProperty(node, key, devPropTypeString)
	if !ok {
		return ""
	}
	return trimNul(decodeUTF16(data))
}

func devtreeStrings(node uint32, key devPropKey) []string {
	data, ok := devtreeProperty(node, key, devPropTypeStringList)
	if !ok {
		return nil
	}
	return splitNul(decodeUTF16(data))
}

func devtreeNumber(node uint32, key devPropKey) uint32 {
	data, ok := devtreeProperty(node, key, devPropTypeUint32)
	if !ok || len(data) != 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(data)
}

func decodeUTF16(b []byte) string {
	if len(b) < 2 {
		return ""
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

// encodeUTF16Multi renders a REG_MULTI_SZ: each entry NUL-terminated, then a
// last NUL.
func encodeUTF16Multi(values []string) []byte {
	var u []uint16
	for _, v := range values {
		u = append(u, utf16.Encode([]rune(v))...)
		u = append(u, 0)
	}
	u = append(u, 0)
	out := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(out[2*i:], c)
	}
	return out
}

// isElevated reports whether this process runs with an administrator's rights.
func isElevated() bool {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}
