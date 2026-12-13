//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	reDeviceID = regexp.MustCompile(`(?i)^USB\\VID_([0-9A-F]{4})&PID_([0-9A-F]{4})\\([^\\]+)$`)
	reClassID  = regexp.MustCompile(`(?i)^USB\\(?:Dev)?Class_([0-9A-F]{2})`)
)

// deviceFromInstanceID turns one instance ID into a Device, reading the device
// tree for the rest.
func deviceFromInstanceID(id string) (Device, bool) {
	match := reDeviceID.FindStringSubmatch(id)
	if match == nil {
		return Device{}, false
	}
	node, ok := devtreeLocate(id, false)
	if !ok {
		return Device{}, false
	}
	service := devtreeString(node, propService)
	var classes []string
	interfaces := map[byte]bool{}
	// Below a hub are other devices, which are listed themselves; below any
	// other device are its own interfaces and functions.
	if strings.HasPrefix(strings.ToLower(service), "usbhub") {
		classes = append(classes, "USB")
		interfaces[0x09] = true
	} else {
		collectClasses(node, &classes, interfaces, 0)
	}
	name := devtreeString(node, propBusReportedDesc)
	if name == "" {
		name = devtreeString(node, propFriendlyName)
	}
	if name == "" {
		name = devtreeString(node, propDeviceDesc)
	}
	if name == "" {
		name = id
	}
	locations := devtreeStrings(node, propLocationPaths)
	location := ""
	if len(locations) > 0 {
		location = locations[0]
	}
	vendor, _ := strconv.ParseUint(match[1], 16, 16)
	product, _ := strconv.ParseUint(match[2], 16, 16)
	var codes []byte
	for code := range interfaces {
		codes = append(codes, code)
	}
	sortBytes(codes)
	return Device{
		InstanceID:       id,
		Vendor:           uint16(vendor),
		Product:          uint16(product),
		Name:             strings.TrimSpace(name),
		Manufacturer:     strings.TrimSpace(devtreeString(node, propManufacturer)),
		Service:          service,
		Location:         location,
		Classes:          classes,
		InterfaceClasses: codes,
		// Windows makes up an instance name with ampersands in it where the
		// device has no serial number of its own.
		HasSerial: !strings.Contains(match[3], "&"),
		Removable: devtreeNumber(node, propCapabilities)&0x4 != 0,
	}, true
}

// collectClasses walks a device's children for their classes and USB interface
// class codes.
func collectClasses(node uint32, classes *[]string, interfaces map[byte]bool, depth int) {
	if c := devtreeString(node, propClass); c != "" {
		*classes = appendUnique(*classes, c)
	}
	// The device's own compatible IDs name its class, or say it is composite;
	// then its interfaces, one level down, name theirs.
	if depth <= 1 {
		for _, compatible := range devtreeStrings(node, propCompatibleIDs) {
			m := reClassID.FindStringSubmatch(compatible)
			if m == nil {
				continue
			}
			code, err := strconv.ParseUint(m[1], 16, 8)
			if err != nil {
				continue
			}
			if code != 0 || depth == 1 {
				interfaces[byte(code)] = true
			}
		}
	}
	if depth >= 6 {
		return
	}
	for _, child := range devtreeChildNodes(node) {
		collectClasses(child, classes, interfaces, depth+1)
	}
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if equalFold(existing, v) {
			return list
		}
	}
	return append(list, v)
}

func sortBytes(b []byte) {
	for i := 1; i < len(b); i++ {
		for j := i; j > 0 && b[j] < b[j-1]; j-- {
			b[j], b[j-1] = b[j-1], b[j]
		}
	}
}
