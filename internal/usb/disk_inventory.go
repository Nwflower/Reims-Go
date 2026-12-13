//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// diskEntry is a disk Windows has, as the inventory saw it. No serial number is
// read.
type diskEntry struct {
	Number int
	// Instance is the disk's device instance.
	Instance string
	// USBDevice is the USB device the disk hangs off, or "" for a disk on another bus.
	USBDevice  string
	BusType    int
	Size       int64
	SectorSize int
	HasMedium  bool
	// RemovableMedia says Windows takes the medium for one that can be taken out
	// (sticks, card readers) rather than a fixed disk.
	RemovableMedia bool
	Vendor         string
	Product        string
}

// volumeEntry is a volume, the disks its extents lie on, and where it is mounted.
type volumeEntry struct {
	Name  string
	Disks []int
	Paths []string
}

// diskInventory is every disk and volume, and the volumes Windows itself needs
// (system, boot, paging, hibernation, crash dump).
type diskInventory struct {
	Disks    []diskEntry
	Volumes  []volumeEntry
	Critical map[string]bool
}

// diskChoice is the outcome of choosing the disk of a USB device: the disk and
// its volumes, or why not, as a session reason code.
type diskChoice struct {
	Disk    *diskEntry
	Volumes []volumeEntry
	Reason  string
	Message string
}

// OK reports whether a disk was chosen.
func (c diskChoice) OK() bool { return c.Disk != nil }

var diskInterfaceClass = guidOf("53f56307-b6bf-11d0-94f2-00a0c91efb8b")

// chooseDisk finds the disk below a USB device and decides whether it may be
// given to a VM. The decision is a pure function over an inventory, so that it is
// tested without disks; reading the inventory is a separate step that needs no
// administrator.
func chooseDisk(usbDevice string, inv diskInventory) diskChoice {
	var below []diskEntry
	for _, d := range inv.Disks {
		if equalFold(d.USBDevice, usbDevice) {
			below = append(below, d)
		}
	}
	refuse := func(reason, message string) diskChoice {
		return diskChoice{Reason: reason, Message: message}
	}
	switch {
	case len(below) == 0:
		return refuse(ReasonRefused, "Windows shows no disk on this device.")
	case len(below) > 1:
		return refuse(ReasonSeveralDisks, "The device has more than one disk (a card reader with several slots); one disk a device is given.")
	}
	disk := below[0]
	if disk.BusType != busTypeUSB {
		return refuse(ReasonRefused, "The disk is not on the USB bus.")
	}
	if !disk.HasMedium || disk.Size <= 0 {
		return refuse(ReasonNoMedium, "There is no medium in the device.")
	}
	var volumes []volumeEntry
	for _, v := range inv.Volumes {
		for _, n := range v.Disks {
			if n == disk.Number {
				volumes = append(volumes, v)
				break
			}
		}
	}
	for _, v := range volumes {
		if inv.Critical[v.Name] {
			return refuse(ReasonSystemDisk, "Windows itself uses this disk (its system, boot, paging or dump volume).")
		}
	}
	for _, v := range volumes {
		for _, n := range v.Disks {
			if n != disk.Number {
				return refuse(ReasonRefused, "A volume on this disk lies on another disk too.")
			}
		}
	}
	chosen := disk
	return diskChoice{Disk: &chosen, Volumes: volumes}
}

// readInventory reads every present disk and volume. It needs no administrator.
func readInventory() diskInventory {
	var inv diskInventory
	for _, path := range interfaces(diskInterfaceClass) {
		instance := interfaceInstance(path)
		if instance == "" {
			continue
		}
		h, err := openDevice(path, false, false, false)
		if err != nil {
			continue // gone between listing and opening
		}
		number, err := deviceNumber(h)
		if err != nil {
			windows.CloseHandle(h)
			continue
		}
		bus, removable, vendor, product := diskDescriptor(h)
		size, sector, medium := int64(0), 512, false
		if s, sec, gerr := geometry(h); gerr == nil {
			size, sector, medium = s, sec, s > 0
		}
		windows.CloseHandle(h)
		inv.Disks = append(inv.Disks, diskEntry{
			Number: number, Instance: instance, USBDevice: usbAncestor(instance),
			BusType: bus, Size: size, SectorSize: sector, HasMedium: medium,
			RemovableMedia: removable, Vendor: vendor, Product: product,
		})
	}
	for _, name := range volumes() {
		var on []int
		if h, err := openDevice(strings.TrimSuffix(name, `\`), false, false, false); err == nil {
			on = volumeDisks(h)
			windows.CloseHandle(h)
		}
		inv.Volumes = append(inv.Volumes, volumeEntry{Name: name, Disks: on, Paths: volumePaths(name)})
	}
	inv.Critical = criticalVolumes(inv.Volumes)
	return inv
}

// diskDescriptor reads bus type, removable media, vendor and product from the
// storage device descriptor.
func diskDescriptor(handle windows.Handle) (bus int, removable bool, vendor, product string) {
	query := make([]byte, 12) // StorageDeviceProperty, PropertyStandardQuery
	d, err := control(handle, ioctlStorageQueryProperty, query, 1024)
	if err != nil || len(d) < 32 {
		return 0, false, "", ""
	}
	at := func(field int) string {
		if len(d) < field+4 {
			return ""
		}
		offset := int(int32(binary.LittleEndian.Uint32(d[field:])))
		if offset <= 0 || offset >= len(d) {
			return ""
		}
		end := offset
		for end < len(d) && d[end] != 0 {
			end++
		}
		return strings.TrimSpace(string(d[offset:end]))
	}
	return int(int32(binary.LittleEndian.Uint32(d[28:]))), len(d) > 10 && d[10] != 0, at(12), at(16)
}

// criticalVolumes is the volumes Windows needs: its own (which also holds the
// hibernation file), the boot partition, and those holding page or dump files.
func criticalVolumes(list []volumeEntry) map[string]bool {
	critical := map[string]bool{}
	add := func(path string) {
		if path == "" {
			return
		}
		if v := volumeOf(path); v != "" {
			critical[v] = true
		}
	}
	add(os.Getenv("SystemRoot"))
	add(system32())
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\Setup`, registry.QUERY_VALUE); err == nil {
		if boot, _, err := key.GetStringValue("SystemPartition"); err == nil {
			for _, v := range list {
				if equalFold(kernelName(v.Name), boot) {
					critical[v.Name] = true
				}
			}
		}
		key.Close()
	}
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Memory Management`, registry.QUERY_VALUE); err == nil {
		var files []string
		if v, _, err := key.GetStringsValue("ExistingPageFiles"); err == nil {
			files = append(files, v...)
		}
		if v, _, err := key.GetStringsValue("PagingFiles"); err == nil {
			files = append(files, v...)
		}
		key.Close()
		for _, file := range files {
			path := strings.TrimPrefix(file, `\??\`)
			path = strings.Fields(path)[0]
			if len(path) >= 2 && path[1] == ':' {
				add(path[:2] + `\`)
			}
		}
	}
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\CrashControl`, registry.QUERY_VALUE); err == nil {
		for _, name := range []string{"DumpFile", "DedicatedDumpFile", "MinidumpDir"} {
			if p, _, err := key.GetStringValue(name); err == nil {
				add(os.ExpandEnv(p))
			}
		}
		key.Close()
	}
	return critical
}

// vmFilesOn is a file the VM needs that lies on a volume of the disk (its
// configuration, its disks, the runtime), or "".
func vmFilesOn(choice diskChoice, paths []string) string {
	vols := map[string]bool{}
	for _, v := range choice.Volumes {
		vols[strings.ToUpper(v.Name)] = true
	}
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		if v := volumeOf(abs); v != "" && vols[strings.ToUpper(v)] {
			return p
		}
	}
	return ""
}
