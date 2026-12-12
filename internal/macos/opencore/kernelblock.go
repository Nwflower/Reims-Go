package opencore

import (
	"bytes"
	"fmt"
	"strings"
)

// The runtime's OpenCore template claims an iMac20,1 SMBIOS, so macOS
// fabricates a software IOBluetoothHCIController for a Broadcom UART the VM
// does not have. bluetoothd then exits on /dev/cu.BLTH and launchd respawns it
// every ~31 s (KeepAlive SuccessfulExit=false); each respawn re-maps the dyld
// shared cache and trips the pmap_page_protect race at high vCPU counts
// (Reims-Go#299). Kernel > Block must keep the family out of the kernel cache.
const (
	bluetoothFamilyBundleID = "com.apple.iokit.IOBluetoothFamily"
	bluetoothBlockComment   = "Block Bluetooth: none in VM"
	// Strategy must be Exclude: the default Disable only fails the kmod startup
	// code, which does nothing to Apple drivers macOS 26 ships inside the
	// Kernel Collection.
	kernelBlockExcludeStrategy = "Exclude"
	kernelBlockAnyArch         = "Any"
)

// kernelBlockWanted lists the fields a Bluetooth rule needs to take effect,
// keyed as OpenCore names them, with the canonical value element for each.
var kernelBlockWanted = []struct{ key, xml string }{
	{"Arch", "<string>" + kernelBlockAnyArch + "</string>"},
	{"Enabled", "<true/>"},
	{"Strategy", "<string>" + kernelBlockExcludeStrategy + "</string>"},
}

// findKernelBlockArray returns the Kernel > Block array of a parsed OpenCore
// config.plist, or nil when the plist has none.
func findKernelBlockArray(root *xmlElem) *xmlElem {
	top := findRootDict(root)
	_, kernel := dictLookup(top, "Kernel")
	_, block := dictLookup(kernel, "Block")
	if block != nil && block.name == "array" {
		return block
	}
	return nil
}

// kernelBlockBluetoothRule returns the first Kernel > Block entry whose
// Identifier names the Bluetooth family, or nil when none exists.
func kernelBlockBluetoothRule(block *xmlElem) *xmlElem {
	if block == nil {
		return nil
	}
	for _, rule := range block.children {
		if rule.name != "dict" {
			continue
		}
		if _, id := dictLookup(rule, "Identifier"); id != nil && id.text == bluetoothFamilyBundleID {
			return rule
		}
	}
	return nil
}

// kernelBlockFieldInEffect reports whether val already carries the wanted
// value for key.
func kernelBlockFieldInEffect(key string, val *xmlElem) bool {
	switch key {
	case "Enabled":
		return val.name == "true"
	case "Strategy":
		return val.name == "string" && val.text == kernelBlockExcludeStrategy
	default: // Arch
		return val.name == "string" && val.text == kernelBlockAnyArch
	}
}

// insertBeforeClose returns a byte patch that inserts text right before the
// closing tag of el, re-adding the closing line's indentation.
func insertBeforeClose(src []byte, el *xmlElem, text string) bytePatch {
	closeIndent := lineIndent(src, el.contentEnd)
	insertPos := el.contentEnd
	for insertPos > el.contentStart && (src[insertPos-1] == ' ' || src[insertPos-1] == '\t') {
		insertPos--
	}
	return bytePatch{start: insertPos, end: el.contentEnd, repl: []byte(text + closeIndent)}
}

// childIndent returns the indentation of el's first child line, or one level
// deeper than its closing tag when el is empty.
func childIndent(src []byte, el *xmlElem) string {
	if len(el.children) > 0 {
		return lineIndent(src, el.children[0].start)
	}
	return lineIndent(src, el.contentEnd) + "\t"
}

// normalizeKernelBlockRule returns the byte patches that turn rule into an
// enabled Exclude (Arch=Any) entry: differing values are replaced in place and
// missing keys are inserted before </dict>. It returns nil when the rule is
// already in effect.
func normalizeKernelBlockRule(src []byte, rule *xmlElem, nl string) []bytePatch {
	entryIndent := childIndent(src, rule)
	var patches []bytePatch
	var inserts strings.Builder
	for _, want := range kernelBlockWanted {
		_, val := dictLookup(rule, want.key)
		switch {
		case val == nil:
			fmt.Fprintf(&inserts, "<key>%s</key>%s%s%s%s", want.key, nl, entryIndent, want.xml, nl)
		case !kernelBlockFieldInEffect(want.key, val):
			patches = append(patches, bytePatch{start: val.start, end: val.end, repl: []byte(want.xml)})
		}
	}
	if inserts.Len() > 0 {
		patches = append(patches, insertBeforeClose(src, rule, entryIndent+inserts.String()))
	}
	return patches
}

// appendKernelBlockRule returns the byte patch that appends a new enabled
// Exclude rule for the Bluetooth family to the Kernel > Block array, matching
// the array's existing indentation.
func appendKernelBlockRule(src []byte, block *xmlElem, nl string) bytePatch {
	dictIndent := childIndent(src, block)
	keyIndent := dictIndent + "\t"
	if len(block.children) > 0 && len(block.children[0].children) > 0 {
		keyIndent = lineIndent(src, block.children[0].children[0].start)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s<dict>%s", dictIndent, nl)
	entry := func(key, xml string) {
		fmt.Fprintf(&b, "%s<key>%s</key>%s%s%s%s", keyIndent, key, nl, keyIndent, xml, nl)
	}
	entry("Arch", "<string>"+kernelBlockAnyArch+"</string>")
	entry("Comment", "<string>"+bluetoothBlockComment+"</string>")
	entry("Enabled", "<true/>")
	entry("Identifier", "<string>"+bluetoothFamilyBundleID+"</string>")
	entry("Strategy", "<string>"+kernelBlockExcludeStrategy+"</string>")
	fmt.Fprintf(&b, "%s</dict>%s", dictIndent, nl)
	if block.selfClosing {
		return bytePatch{start: block.start, end: block.end, repl: []byte("<array>" + nl + b.String() + lineIndent(src, block.contentEnd) + "</array>")}
	}
	return insertBeforeClose(src, block, b.String())
}

// patchKernelBlockBluetooth returns a modified copy of an OpenCore XML
// config.plist whose Kernel > Block holds an enabled Exclude (Arch=Any) rule
// for the Bluetooth family. An existing rule with that Identifier is
// normalized in place instead of duplicated, and everything outside that rule
// is preserved byte-for-byte. Nothing changes when the plist has no
// Kernel > Block array or the rule is already in effect.
func patchKernelBlockBluetooth(src []byte) ([]byte, bool, error) {
	root, err := parsePlistTree(src)
	if err != nil {
		return nil, false, err
	}
	block := findKernelBlockArray(root)
	if block == nil {
		return nil, false, nil
	}
	nl := "\n"
	if bytes.Contains(src, []byte("\r\n")) {
		nl = "\r\n"
	}
	var patches []bytePatch
	if rule := kernelBlockBluetoothRule(block); rule != nil {
		patches = normalizeKernelBlockRule(src, rule, nl)
	} else {
		patches = append(patches, appendKernelBlockRule(src, block, nl))
	}
	if len(patches) == 0 {
		return nil, false, nil
	}
	return applyBytePatches(src, patches), true, nil
}
