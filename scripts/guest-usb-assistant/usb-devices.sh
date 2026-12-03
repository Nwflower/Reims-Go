#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Adapted from mango6i/reims-go-usb-passthrough v1.6
# (903dcfedcd8f4f4c63cb96947c40e74fcf586a0e), diagnose.sh.
set -eu

parse_tree() {
    LC_ALL=C /usr/bin/awk '
        function number(value, i, n) {
            sub(/^.*=[[:space:]]*/, "", value)
            sub(/[[:space:]]*$/, "", value)
            if (value ~ /^[0-9]+$/) return value + 0
            value = tolower(value)
            if (value !~ /^0x[0-9a-f]+$/) return -1
            n = 0
            for (i = 3; i <= length(value); i++) {
                n = n * 16 + index("0123456789abcdef", substr(value, i, 1)) - 1
            }
            return n
        }

        function collect(    kind) {
            if (!device || vendor != 1452) return
            if (product >= 4752 && product <= 4799) {
                if (name ~ /iphone/) kind = "iphone"
                else if (name ~ /ipad/) kind = "ipad"
                else if (name ~ /ipod/) kind = "ipod"
                else kind = "mobile"
            } else if (product >= 4736 && product <= 4739) {
                kind = "recovery"
            } else if (product == 4647) {
                kind = "dfu"
            }
            if (kind != "") printf "%s\t%04X\t%s\n", kind, product, location
        }

        /^[[:space:]|+]*-o[[:space:]]/ {
            collect()
            inventory = 1
            device = ($0 ~ /<class (IOUSBHostDevice|IOUSBDevice)[,>]/)
            vendor = product = -1
            name = tolower($0)
            location = "-"
            if (match(name, /@[0-9a-f]+[[:space:]]/)) {
                location = substr(name, RSTART + 1, RLENGTH - 2)
            }
            next
        }
        device && /"idVendor"[[:space:]]*=/ { vendor = number($0) }
        device && /"idProduct"[[:space:]]*=/ { product = number($0) }
        device && /"(USB Product Name|kUSBProductString)"[[:space:]]*=/ { name = name " " tolower($0) }
        END {
            collect()
            if (!inventory) exit 1
        }'
}

case $# in
    0)
        tree=$(/usr/sbin/ioreg -p IOUSB -l -w0)
        printf '%s\n' "$tree" | parse_tree
        ;;
    1)
        [ "$1" = --parse-stdin ] || exit 2
        parse_tree
        ;;
    *)
        exit 2
        ;;
esac
