#!/usr/bin/env python3
"""Build a separate OpenCore image for a CSR8510 A10 on Windows / Sequoia."""
import argparse
import hashlib
import json
from pathlib import Path
import plistlib
import subprocess
from tempfile import TemporaryDirectory
from zipfile import ZipFile

from pyfatfs.PyFatFS import PyFatFS

GUID = "7C436110-AB2A-4BBB-A880-FE41995C9F82"
CONFIG = "EFI/OC/config.plist"
ESP = 1024 * 1024
NVRAM = {"bluetoothExternalDongleFailed": bytes(1), "bluetoothInternalControllerInfo": bytes(14)}
RELEASES = {
    "OpenCore": "2011e8b7216ecb2645d97ea710df965947edd406846e92050b9bc4190be6d27b",
    "Lilu": "53967d7dcfaab01023a33df2e969a89522f13d6654a6a56ac4711b62dabf3ab8",
    "BlueToolFixup": "e1c1c55347526d031a8ae2fdd1f52efa3019161e497fb38e1cfa809752f8af21",
}


def release(path, name):
    with path.open("rb") as archive:
        if hashlib.file_digest(archive, "sha256").hexdigest() != RELEASES[name]:
            raise ValueError(f"Wrong SHA-256 for {name}: {path.name}")
    return ZipFile(path)


def run(*command):
    return subprocess.run(command, check=True, timeout=90, stdout=subprocess.PIPE).stdout


def configure(config, files, name, archive):
    bundle = name + ".kext"
    entries = config["Kernel"]["Add"]
    if any(item["BundlePath"].lower() == bundle.lower() for item in entries):
        raise ValueError(f"{bundle} already configured. Start with the original backup.")
    binary = "Contents/MacOS/" + name
    for part in ["Contents/Info.plist", binary]:
        path = f"{bundle}/{part}"
        files["EFI/OC/Kexts/" + path] = archive.read(path)
    entries.append(dict(Arch="x86_64", BundlePath=bundle, Comment=name, Enabled=True,
                        ExecutablePath=binary, MaxKernel="24.99.99", MinKernel="24.0.0",
                        PlistPath="Contents/Info.plist"))


def build(args, folder):
    raw = folder / "oc.raw"
    output = folder / "oc.qcow2"
    info = json.loads(run(args.qemu_img, "info", "--output=json", "-f", "qcow2", args.image))
    if info["virtual-size"] != 128 << 20 or "backing-filename" in info:
        raise ValueError("Expected a standalone 128 MiB Reims OpenCore image")
    run(args.qemu_img, "convert", "-f", "qcow2", "-O", "raw", args.image, raw)
    files = {}
    with release(args.opencore_zip, "OpenCore") as oc, PyFatFS(str(raw), offset=ESP) as volume:
        if volume.readbytes("EFI/OC/OpenCore.efi") != oc.read("X64/EFI/OC/OpenCore.efi"):
            raise ValueError("Expected OpenCore 1.0.8 RELEASE x64")
        config = plistlib.loads(volume.readbytes(CONFIG))
        original = {path: volume.readbytes(path) for path in volume.walk.files()
                    if path.lstrip("/").lower() != CONFIG.lower()}
        for name, path in [("Lilu", args.lilu_zip), ("BlueToolFixup", args.brcm_zip)]:
            if volume.exists(f"EFI/OC/Kexts/{name}.kext"):
                raise ValueError(f"{name} already present. Use the original backup.")
            with release(path, name) as archive:
                configure(config, files, name, archive)
        nvram = config["NVRAM"]
        for key, value in NVRAM.items():
            variables = nvram["Add"].setdefault(GUID, {})
            if variables.get(key, value) != value:
                raise ValueError(f"Conflicting NVRAM setting: {key}")
            variables[key] = value
            remove = nvram["Delete"].setdefault(GUID, [])
            if key not in remove:
                remove.append(key)
        for path, contents in files.items():
            volume.makedirs(path.rsplit("/", 1)[0], recreate=True)
            volume.writebytes(path, contents)
        volume.remove(CONFIG)
        volume.writebytes(CONFIG, plistlib.dumps(config, sort_keys=False))
        validator = folder / "ocvalidate.exe"
        validator.write_bytes(oc.read("Utilities/ocvalidate/ocvalidate.exe"))
    with PyFatFS(str(raw), offset=ESP, read_only=True) as volume:
        for path, contents in (original | files).items():
            if volume.readbytes(path) != contents:
                raise ValueError(f"Verification failed: {path}")
        saved = volume.readbytes(CONFIG)
        if plistlib.loads(saved) != config:
            raise ValueError("OpenCore configuration read-back failed")
        plist = folder / "config.plist"
        plist.write_bytes(saved)
    subprocess.run([validator, plist], check=True, timeout=30)
    run(args.qemu_img, "convert", "-f", "raw", "-O", "qcow2", raw, output)
    run(args.qemu_img, "check", output)
    run(args.qemu_img, "compare", "-f", "raw", "-F", "qcow2", raw, output)
    output.rename(args.output)  # Windows refuses to overwrite an existing destination.


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ["image", "output", "qemu-img", "opencore-zip", "lilu-zip", "brcm-zip"]:
        parser.add_argument("--" + option, type=Path, required=True)
    args = parser.parse_args()
    if args.output.exists():
        parser.error("Choose a new output file")
    try:
        with TemporaryDirectory(dir=args.output.resolve().parent) as temp:
            build(args, Path(temp))
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")
    print(args.output)


if __name__ == "__main__":
    main()
