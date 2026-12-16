package reims

import (
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/qmp"
)

// IsOfflineInstallerPath reports whether an attached installer path is a
// reims-util offline installer raw image (not a UDIF .dmg).
func IsOfflineInstallerPath(path string) bool {
	lower := strings.ToLower(strings.TrimSpace(path))
	return strings.Contains(lower, "offline-installer") && !strings.HasSuffix(lower, ".dmg")
}

// StripOfflineHelperArgs removes any reims-go managed offline helper USB disk
// arguments from QEMU extra-args while leaving all other arguments intact.
func StripOfflineHelperArgs(existing string) string {
	tokens := qmp.SplitArgs(existing)
	cleaned := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "-drive" && i+1 < len(tokens) && strings.Contains(tokens[i+1], "id=reimshelp,") {
			i++
			continue
		}
		if tok == "-device" && i+1 < len(tokens) && strings.Contains(tokens[i+1], "id=reimshelp-dev,") {
			i++
			continue
		}
		cleaned = append(cleaned, tok)
	}
	return strings.Join(cleaned, " ")
}

// MergeOfflineHelperArgs idempotently attaches helperImgPath as a read-only USB
// storage volume on xhci.0 (appearing as /Volumes/REIMSHELP in macOS Recovery).
func MergeOfflineHelperArgs(existing, helperImgPath string) string {
	base := StripOfflineHelperArgs(existing)
	// QEMU drive option syntax escapes commas by doubling them, and shlex
	// preserves single-quoted paths containing spaces or backslashes.
	escapedPath := strings.ReplaceAll(helperImgPath, ",", ",,")
	escapedPath = strings.ReplaceAll(escapedPath, `\`, `/`)
	driveVal := fmt.Sprintf("id=reimshelp,if=none,format=raw,readonly=on,file=%s", escapedPath)
	if strings.ContainsAny(driveVal, " \t") {
		driveVal = `"` + strings.ReplaceAll(driveVal, `"`, `\"`) + `"`
	}
	helperArgs := fmt.Sprintf("-drive %s -device usb-storage,id=reimshelp-dev,drive=reimshelp,bus=xhci.0", driveVal)
	if base == "" {
		return helperArgs
	}
	return base + " " + helperArgs
}

// StripProvisionArgs removes any reims-go managed per-VM provisioning USB disk
// arguments from QEMU extra-args while leaving all other arguments intact.
func StripProvisionArgs(existing string) string {
	tokens := qmp.SplitArgs(existing)
	cleaned := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "-drive" && i+1 < len(tokens) && strings.Contains(tokens[i+1], "id=reimsprov,") {
			i++
			continue
		}
		if tok == "-device" && i+1 < len(tokens) && strings.Contains(tokens[i+1], "id=reimsprov-dev,") {
			i++
			continue
		}
		cleaned = append(cleaned, tok)
	}
	return strings.Join(cleaned, " ")
}

// MergeProvisionArgs idempotently attaches provImgPath as a read-only USB
// storage volume on xhci.0 (appearing as /Volumes/REIMSPROV in macOS Recovery).
func MergeProvisionArgs(existing, provImgPath string) string {
	base := StripProvisionArgs(existing)
	escapedPath := strings.ReplaceAll(provImgPath, ",", ",,")
	escapedPath = strings.ReplaceAll(escapedPath, `\`, `/`)
	driveVal := fmt.Sprintf("id=reimsprov,if=none,format=raw,readonly=on,file=%s", escapedPath)
	if strings.ContainsAny(driveVal, " \t") {
		driveVal = `"` + strings.ReplaceAll(driveVal, `"`, `\"`) + `"`
	}
	provArgs := fmt.Sprintf("-drive %s -device usb-storage,id=reimsprov-dev,drive=reimsprov,bus=xhci.0", driveVal)
	if base == "" {
		return provArgs
	}
	return base + " " + provArgs
}

// HasGuestToolsArgs reports whether the REIMSTOOLS virtual USB disk is attached.
func HasGuestToolsArgs(existing string) bool {
	return strings.Contains(existing, "id=reimstools,")
}

// StripGuestToolsArgs removes any reims-go managed REIMSTOOLS USB disk args.
func StripGuestToolsArgs(existing string) string {
	tokens := qmp.SplitArgs(existing)
	cleaned := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "-drive" && i+1 < len(tokens) && strings.Contains(tokens[i+1], "id=reimstools,") {
			i++
			continue
		}
		if tok == "-device" && i+1 < len(tokens) && strings.Contains(tokens[i+1], "id=reimstools-dev,") {
			i++
			continue
		}
		cleaned = append(cleaned, tok)
	}
	return strings.Join(cleaned, " ")
}

// MergeGuestToolsArgs idempotently attaches toolsImgPath as a read-only USB
// storage volume on xhci.0 (appearing as /Volumes/REIMSTOOLS in macOS).
func MergeGuestToolsArgs(existing, toolsImgPath string) string {
	base := StripGuestToolsArgs(existing)
	escapedPath := strings.ReplaceAll(toolsImgPath, ",", ",,")
	escapedPath = strings.ReplaceAll(escapedPath, `\`, `/`)
	driveVal := fmt.Sprintf("id=reimstools,if=none,format=raw,readonly=on,file=%s", escapedPath)
	if strings.ContainsAny(driveVal, " \t") {
		driveVal = `"` + strings.ReplaceAll(driveVal, `"`, `\"`) + `"`
	}
	toolsArgs := fmt.Sprintf("-drive %s -device usb-storage,id=reimstools-dev,drive=reimstools,bus=xhci.0", driveVal)
	if base == "" {
		return toolsArgs
	}
	return base + " " + toolsArgs
}
