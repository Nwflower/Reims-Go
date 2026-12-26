"""Check the tested CSR USB ID, Windows driver and QEMU before editing a VM."""
import argparse
from pathlib import Path
import re
import subprocess
import winreg


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--qemu", type=Path, required=True)
    args = parser.parse_args()
    devices = subprocess.check_output(
        ["pnputil.exe", "/enum-devices", "/connected", "/bus", "USB"], timeout=30
    ).decode("ascii", errors="replace")
    matches = re.findall(r"USB\\VID_0A12&PID_0001\\[A-Za-z0-9&_-]+", devices, re.I)
    if len(matches) != 1:
        parser.error(f"Expected one connected 0A12:0001 adapter, found {len(matches)}")
    key = "SYSTEM\\CurrentControlSet\\Enum\\" + matches[0]
    with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, key) as device:
        ids = winreg.QueryValueEx(device, "HardwareID")[0]
        try:
            service = winreg.QueryValueEx(device, "Service")[0]
        except FileNotFoundError:
            service = "unbound"
    print(f"{ids[0]}  Driver: {service}")
    if r"USB\VID_0A12&PID_0001&REV_8891" not in ids:
        parser.error("Untested revision. Check the compatibility notes.")
    if service.lower() != "winusb":
        parser.error("Install WinUSB only for the external CSR adapter, then retry.")
    probe = subprocess.run([args.qemu, "-device", "usb-host,help"], timeout=15,
                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if probe.returncode or not all(key in probe.stdout for key in (b"vendorid", b"productid")):
        parser.error("This QEMU build lacks the required usb-host options")
    print("For a VM with xhci.0, append once to Extra QEMU arguments:")
    print("-device usb-host,id=csrbt,bus=xhci.0,vendorid=0x0a12,productid=0x0001")


if __name__ == "__main__":
    main()
