// SPDX-License-Identifier: GPL-2.0-or-later

// Package usb gives a running virtual machine the USB devices of this
// computer: a device as itself through QEMU's usb-redir port (an iPhone or an
// iPad shows up in Finder and Xcode), or the disk of a USB storage device as a
// virtual USB disk served over NBD.
//
// It is a port of the USB passthrough of weims-vgpu
// (https://github.com/H0yeR404/weims-vgpu, manager/Weims.Usb and
// manager/Weims.Core), which is licensed GPL-2.0-or-later. The files of this
// package that carry that SPDX line are derived from it and stay under the same
// license: the license text is NOTICE.md at the repository root together with
// libusb-win32/COPYING_GPL.txt in this directory, which is also the license of
// the driver binary embedded here. Because a work that combines them with
// Reims-Go's Apache-2.0 code is distributed under GPLv3, that is the version
// taken from "or later". Reims-Go's own code outside this package is
// Apache-2.0.
//
// The shape of the port follows the original:
//
//	host.go             what Windows lists, and what may be given (UsbHost.cs)
//	devtree.go          cfgmgr32 for one device: present, started, filters (DeviceTree.cs)
//	driver_helper.go    the elevated part: libusb0 as an upper filter (DriverSession.cs)
//	libusb0.go          libusb-win32's requests through DeviceIoControl (Libusb0.cs)
//	libusb0_device.go   one device behind that driver (Libusb0Device.cs)
//	redir_*.go          the usbredir protocol, host end (Redir/*.cs)
//	disk_*.go           the disk inventory, volume locks, the raw disk (Disk/*.cs)
//	nbd.go              the NBD server QEMU reads the disk through (NbdServer.cs)
//	session.go          the per-device process that holds it (Forwarder.cs, DiskAttach.cs)
//	attach.go           what a device may be given as, and on which port
//	view.go             one VM's devices and ports, as the window and CLI show them
//
// A session is a process of its own, started by the desktop window or the
// command line, so that a device stays with the VM while the window is closed.
// What a session did is in a state file beside the VM's configuration, which
// the window, the command line and a repair read.
//
// What has been checked so far is that this builds for Windows and for macOS,
// that the architecture gates pass, that devices are listed and refused as they
// should be, that a stick's volumes are locked and served over NBD (the helper's
// log says "ready: Serving the disk"), and that qmp.Conn.PlugUSBDisk puts that
// disk into a real VM: against the runtime's QEMU the guest was handed a
// usb-bot with a scsi-hd on it reading nbd+unix:///disk?socket=..., and taking
// it out again left nothing behind. What is still 待验证 is every path that
// touches the driver filter (an iPhone or an iPad through libusb0 and
// usbredir), and a whole round trip with a real stick in a real VM.
package usb
