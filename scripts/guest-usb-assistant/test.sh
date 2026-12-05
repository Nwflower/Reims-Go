#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu

src=$(CDPATH='' cd "$(dirname "$0")" && pwd -P)
probe="$src/usb-devices.sh"

actual=$(sh "$probe" --parse-stdin <<'TREE'
+-o Root  <class IORegistryEntry, id 0x100, retain 2>
  +-o QEMU XHCI@0  <class AppleUSBXHCI, id 0x101, retain 3>
    +-o QEMU USB Tablet@00100000  <class IOUSBHostDevice, id 0x102, retain 4>
        "idVendor" = 1575
        "idProduct" = 1
    +-o iPad@00200000  <class IOUSBHostDevice, id 0x103, retain 4>
        "idVendor" = 1452
        "idProduct" = 4779
        "USB Serial Number" = "synthetic-fixture"
    +-o Device@00300000  <class IOUSBDevice, id 0x104, retain 4>
        "idVendor" = 0x05ac
        "idProduct" = 0x12a8
        "kUSBProductString" = "iPhone"
    +-o Recovery@00400000  <class IOUSBHostDevice, id 0x105, retain 4>
        "idVendor" = 0x05ac
        "idProduct" = 4737
    +-o DFU@00500000  <class IOUSBHostDevice, id 0x106, retain 4>
        "idVendor" = 0x05ac
        "idProduct" = 0x1227
TREE
)
expected=$(printf 'ipad\t12AB\t00200000\niphone\t12A8\t00300000\nrecovery\t1281\t00400000\ndfu\t1227\t00500000')
if [ "$actual" != "$expected" ]; then
    printf 'Unexpected IOUSB inventory:\n%s\n' "$actual" >&2
    exit 1
fi
if [ -n "$(printf '+-o Root <class IORegistryEntry, id 0x100>\n' | sh "$probe" --parse-stdin)" ]; then
    echo 'A USB tree without mobile devices should have no rows.' >&2
    exit 1
fi
if sh "$probe" --parse-stdin </dev/null; then
    echo 'An unreadable USB inventory should fail.' >&2
    exit 1
fi
echo 'USB inventory fixtures passed.'
