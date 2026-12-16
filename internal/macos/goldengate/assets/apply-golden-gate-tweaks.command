#!/bin/sh
set -e

echo "Applying macOS 27 Golden Gate stability tweaks..."
echo "  - METAL_ERROR_MODE = 5"
echo "  - Disable idle/display/disk sleep & Power Nap (sleep breaks WHPX vGPU)"
sudo defaults write /Library/Preferences/.GlobalPreferences METAL_ERROR_MODE -int 5
sudo chmod 644 /Library/Preferences/.GlobalPreferences.plist
sudo /usr/bin/pmset -a sleep 0 displaysleep 0 disksleep 0 powernap 0 hibernatemode 0

if [ -x /private/var/db/reims-arm64-tools/bin/hao ]; then
    sudo mkdir -p /usr/local/bin
    sudo ln -sfn /private/var/db/reims-arm64-tools/bin/hao /usr/local/bin/hao
    echo "  - Linked /usr/local/bin/hao"
fi
if [ -x /private/var/db/reims-arm64-tools/bin/hao-stub ]; then
    sudo mkdir -p /usr/local/bin
    sudo ln -sfn /private/var/db/reims-arm64-tools/bin/hao-stub /usr/local/bin/hao-stub
fi

echo "Done! Reboot macOS once for METAL_ERROR_MODE to take full effect."
