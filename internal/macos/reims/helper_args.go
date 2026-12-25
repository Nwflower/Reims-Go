package reims

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/qmp"
)

// IsOfflineInstallerPath reports whether an attached installer path is a
// reims-util offline installer raw image (not a UDIF .dmg).
func IsOfflineInstallerPath(path string) bool {
	lower := strings.ToLower(strings.TrimSpace(path))
	return strings.Contains(lower, "offline-installer") && !strings.HasSuffix(lower, ".dmg")
}

func stripManagedUSBArgs(existing, id string) string {
	driveMatch := "id=" + id + ","
	devMatch := "id=" + id + "-dev,"
	tokens := qmp.SplitArgs(existing)
	cleaned := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "-drive" && i+1 < len(tokens) && strings.Contains(tokens[i+1], driveMatch) {
			i++
			continue
		}
		if tok == "-device" && i+1 < len(tokens) && strings.Contains(tokens[i+1], devMatch) {
			i++
			continue
		}
		cleaned = append(cleaned, tok)
	}
	return strings.Join(cleaned, " ")
}

func mergeManagedUSBArgs(existing, imgPath, id string) string {
	base := stripManagedUSBArgs(existing, id)
	// QEMU drive option syntax escapes commas by doubling them, and shlex
	// preserves single-quoted paths containing spaces or backslashes.
	escapedPath := strings.ReplaceAll(imgPath, ",", ",,")
	escapedPath = strings.ReplaceAll(escapedPath, `\`, `/`)
	driveVal := fmt.Sprintf("id=%s,if=none,format=raw,readonly=on,file=%s", id, escapedPath)
	if strings.ContainsAny(driveVal, " \t") {
		driveVal = `"` + strings.ReplaceAll(driveVal, `"`, `\"`) + `"`
	}
	usbArgs := fmt.Sprintf("-drive %s -device usb-storage,id=%s-dev,drive=%s,bus=xhci.0", driveVal, id, id)
	if base == "" {
		return usbArgs
	}
	return base + " " + usbArgs
}

// StripOfflineHelperArgs removes any reims-go managed offline helper USB disk
// arguments from QEMU extra-args while leaving all other arguments intact.
func StripOfflineHelperArgs(existing string) string {
	return stripManagedUSBArgs(existing, "reimshelp")
}

// MergeOfflineHelperArgs idempotently attaches helperImgPath as a read-only USB
// storage volume on xhci.0 (appearing as /Volumes/REIMSHELP in macOS Recovery).
func MergeOfflineHelperArgs(existing, helperImgPath string) string {
	return mergeManagedUSBArgs(existing, helperImgPath, "reimshelp")
}

// StripProvisionArgs removes any reims-go managed per-VM provisioning USB disk
// arguments from QEMU extra-args while leaving all other arguments intact.
func StripProvisionArgs(existing string) string {
	return stripManagedUSBArgs(existing, "reimsprov")
}

// MergeProvisionArgs idempotently attaches provImgPath as a read-only USB
// storage volume on xhci.0 (appearing as /Volumes/REIMSPROV in macOS Recovery).
func MergeProvisionArgs(existing, provImgPath string) string {
	return mergeManagedUSBArgs(existing, provImgPath, "reimsprov")
}

// HasGuestToolsArgs reports whether the REIMSTOOLS virtual USB disk is attached.
func HasGuestToolsArgs(existing string) bool {
	return strings.Contains(existing, "id=reimstools,")
}

// CheckSuspendGuestTools compares the live REIMSTOOLS drive with the one a
// fresh QEMU would open. A running VM can have changes pending until restart.
func (c *Client) CheckSuspendGuestTools(d VMDetail, live string) error {
	args, err := ShellArgs(d.ExtraArgs)
	if err != nil {
		return err
	}
	var image string
	var device bool
	for i := 0; i < len(args); i++ {
		option, value, inline := strings.Cut(args[i], "=")
		if option != "-drive" && option != "-device" {
			continue
		}
		if !inline {
			i++
			if i == len(args) {
				return fmt.Errorf("missing argument for %s", option)
			}
			value = args[i]
		}
		id := qemuField(value, "id")
		if option == "-drive" && id == "reimstools" {
			file := qemuField(value, "file")
			if image != "" || file == "" || file == "\x00duplicate" {
				return fmt.Errorf("invalid Guest Tools disk configuration")
			}
			if !filepath.IsAbs(file) {
				file = filepath.Join(d.Directory, file)
			}
			image = filepath.Clean(file)
		}
		if option == "-device" && id == "reimstools-dev" {
			device = qemuField(value, "drive") == "reimstools"
		}
	}
	if device != (image != "") {
		return fmt.Errorf("incomplete Guest Tools USB disk configuration")
	}
	if image != live {
		return i18n.NewCodedError(c.Locale, "E_SUSPEND_GUEST_TOOLS_PENDING", "err.suspend.guest_tools_pending", nil, nil)
	}
	return nil
}

// StripGuestToolsArgs removes any reims-go managed REIMSTOOLS USB disk args.
func StripGuestToolsArgs(existing string) string {
	return stripManagedUSBArgs(existing, "reimstools")
}

// MergeGuestToolsArgs idempotently attaches toolsImgPath as a read-only USB
// storage volume on xhci.0 (appearing as /Volumes/REIMSTOOLS in macOS).
func MergeGuestToolsArgs(existing, toolsImgPath string) string {
	return mergeManagedUSBArgs(existing, toolsImgPath, "reimstools")
}
