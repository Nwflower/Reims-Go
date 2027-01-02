package opencore

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

type plistKind int

const (
	plistDict plistKind = iota + 1
	plistArray
	plistString
	plistInt
	plistReal
	plistBool
	plistData
	plistDate
)

type plistKV struct {
	key string
	val *plistNode
}

type plistNode struct {
	kind  plistKind
	dict  []plistKV
	arr   []*plistNode
	str   string
	num   int64
	real  string
	flag  bool
	bytes []byte
}

func newDictNode() *plistNode       { return &plistNode{kind: plistDict} }
func newArrayNode(a ...*plistNode) *plistNode { return &plistNode{kind: plistArray, arr: a} }
func newStringNode(s string) *plistNode       { return &plistNode{kind: plistString, str: s} }
func newIntNode(v int64) *plistNode           { return &plistNode{kind: plistInt, num: v} }
func newBoolNode(v bool) *plistNode           { return &plistNode{kind: plistBool, flag: v} }
func newDataNode(b []byte) *plistNode {
	return &plistNode{kind: plistData, bytes: append([]byte(nil), b...)}
}

func (n *plistNode) get(key string) *plistNode {
	if n == nil || n.kind != plistDict {
		return nil
	}
	for _, kv := range n.dict {
		if kv.key == key {
			return kv.val
		}
	}
	return nil
}

func (n *plistNode) lookupPath(path ...string) *plistNode {
	cur := n
	for _, key := range path {
		cur = cur.get(key)
		if cur == nil {
			return nil
		}
	}
	return cur
}

func (n *plistNode) set(key string, val *plistNode) {
	if n == nil || n.kind != plistDict {
		return
	}
	for i := range n.dict {
		if n.dict[i].key == key {
			n.dict[i].val = val
			return
		}
	}
	n.dict = append(n.dict, plistKV{key: key, val: val})
}

func (n *plistNode) deleteKey(key string) {
	if n == nil || n.kind != plistDict {
		return
	}
	out := n.dict[:0]
	for _, kv := range n.dict {
		if kv.key != key {
			out = append(out, kv)
		}
	}
	n.dict = out
}

func (n *plistNode) ensureDict(path ...string) *plistNode {
	cur := n
	for _, key := range path {
		next := cur.get(key)
		if next == nil || next.kind != plistDict {
			next = newDictNode()
			cur.set(key, next)
		}
		cur = next
	}
	return cur
}

func (n *plistNode) asString() (string, bool) {
	if n == nil || n.kind != plistString {
		return "", false
	}
	return n.str, true
}

func (n *plistNode) asBool() (bool, bool) {
	if n == nil || n.kind != plistBool {
		return false, false
	}
	return n.flag, true
}

func (n *plistNode) asInt() (int64, bool) {
	if n == nil || n.kind != plistInt {
		return 0, false
	}
	return n.num, true
}

func (n *plistNode) asData() ([]byte, bool) {
	if n == nil || n.kind != plistData {
		return nil, false
	}
	return n.bytes, true
}

func parsePlistDoc(src []byte) (*plistNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(src))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil, fmt.Errorf("empty plist XML")
		}
		if err != nil {
			return nil, fmt.Errorf("decode plist XML: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if se.Name.Local == "plist" {
			return readNextPlistValue(dec)
		}
		return decodePlistElement(dec, se.Name.Local)
	}
}

func readNextPlistValue(dec *xml.Decoder) (*plistNode, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("unexpected EOF reading plist value: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return decodePlistElement(dec, t.Name.Local)
		case xml.EndElement:
			return nil, fmt.Errorf("unexpected closing tag </%s>", t.Name.Local)
		}
	}
}

func decodePlistElement(dec *xml.Decoder, tag string) (*plistNode, error) {
	switch tag {
	case "dict":
		d := newDictNode()
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("unterminated <dict>: %w", err)
			}
			switch t := tok.(type) {
			case xml.EndElement:
				if t.Name.Local == "dict" {
					return d, nil
				}
			case xml.StartElement:
				if t.Name.Local != "key" {
					return nil, fmt.Errorf("expected <key> in <dict>, got <%s>", t.Name.Local)
				}
				k, err := readElemText(dec, "key")
				if err != nil {
					return nil, err
				}
				val, err := readNextPlistValue(dec)
				if err != nil {
					return nil, err
				}
				d.set(k, val)
			}
		}
	case "array":
		a := newArrayNode()
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("unterminated <array>: %w", err)
			}
			switch t := tok.(type) {
			case xml.EndElement:
				if t.Name.Local == "array" {
					return a, nil
				}
			case xml.StartElement:
				val, err := decodePlistElement(dec, t.Name.Local)
				if err != nil {
					return nil, err
				}
				a.arr = append(a.arr, val)
			}
		}
	case "string":
		s, err := readElemText(dec, "string")
		if err != nil {
			return nil, err
		}
		return newStringNode(s), nil
	case "integer":
		s, err := readElemText(dec, "integer")
		if err != nil {
			return nil, err
		}
		v, err := strconv.ParseInt(strings.TrimSpace(s), 0, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid plist integer %q: %w", s, err)
		}
		return newIntNode(v), nil
	case "real":
		s, err := readElemText(dec, "real")
		if err != nil {
			return nil, err
		}
		return &plistNode{kind: plistReal, real: strings.TrimSpace(s)}, nil
	case "true":
		if _, err := readElemText(dec, "true"); err != nil {
			return nil, err
		}
		return newBoolNode(true), nil
	case "false":
		if _, err := readElemText(dec, "false"); err != nil {
			return nil, err
		}
		return newBoolNode(false), nil
	case "data":
		s, err := readElemText(dec, "data")
		if err != nil {
			return nil, err
		}
		cleaned := strings.Join(strings.Fields(s), "")
		if cleaned == "" {
			return newDataNode(nil), nil
		}
		raw, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 in plist <data>: %w", err)
		}
		return newDataNode(raw), nil
	case "date":
		s, err := readElemText(dec, "date")
		if err != nil {
			return nil, err
		}
		return &plistNode{kind: plistDate, str: strings.TrimSpace(s)}, nil
	default:
		return nil, fmt.Errorf("unsupported plist tag <%s>", tag)
	}
}

func readElemText(dec *xml.Decoder, endTag string) (string, error) {
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("unterminated <%s>: %w", endTag, err)
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.EndElement:
			if t.Name.Local == endTag {
				return b.String(), nil
			}
		}
	}
}

func marshalPlistDoc(root *plistNode) ([]byte, error) {
	if root == nil || root.kind != plistDict {
		return nil, fmt.Errorf("plist root must be a dictionary")
	}
	var buf bytes.Buffer
	buf.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	buf.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	buf.WriteString("<plist version=\"1.0\">\n")
	if err := writePlistNode(&buf, root, 0); err != nil {
		return nil, err
	}
	buf.WriteString("</plist>\n")
	return buf.Bytes(), nil
}

func writePlistNode(buf *bytes.Buffer, n *plistNode, depth int) error {
	indent := strings.Repeat("\t", depth)
	switch n.kind {
	case plistDict:
		if len(n.dict) == 0 {
			buf.WriteString(indent + "<dict/>\n")
			return nil
		}
		buf.WriteString(indent + "<dict>\n")
		childIndent := strings.Repeat("\t", depth+1)
		for _, kv := range n.dict {
			buf.WriteString(childIndent + "<key>")
			if err := xml.EscapeText(buf, []byte(kv.key)); err != nil {
				return err
			}
			buf.WriteString("</key>\n")
			if err := writePlistNode(buf, kv.val, depth+1); err != nil {
				return err
			}
		}
		buf.WriteString(indent + "</dict>\n")
	case plistArray:
		if len(n.arr) == 0 {
			buf.WriteString(indent + "<array/>\n")
			return nil
		}
		buf.WriteString(indent + "<array>\n")
		for _, item := range n.arr {
			if err := writePlistNode(buf, item, depth+1); err != nil {
				return err
			}
		}
		buf.WriteString(indent + "</array>\n")
	case plistString:
		buf.WriteString(indent + "<string>")
		if err := xml.EscapeText(buf, []byte(n.str)); err != nil {
			return err
		}
		buf.WriteString("</string>\n")
	case plistInt:
		buf.WriteString(indent + "<integer>" + strconv.FormatInt(n.num, 10) + "</integer>\n")
	case plistReal:
		buf.WriteString(indent + "<real>" + n.real + "</real>\n")
	case plistBool:
		if n.flag {
			buf.WriteString(indent + "<true/>\n")
		} else {
			buf.WriteString(indent + "<false/>\n")
		}
	case plistData:
		if len(n.bytes) == 0 {
			buf.WriteString(indent + "<data></data>\n")
			return nil
		}
		buf.WriteString(indent + "<data>" + base64.StdEncoding.EncodeToString(n.bytes) + "</data>\n")
	case plistDate:
		buf.WriteString(indent + "<date>")
		if err := xml.EscapeText(buf, []byte(n.str)); err != nil {
			return err
		}
		buf.WriteString("</date>\n")
	default:
		return fmt.Errorf("unknown plist node kind %d", n.kind)
	}
	return nil
}

// defaultBaseConfigPlist returns a clean OpenCore 1.0.8 config.plist base
// dictionary used when no external Sample.plist is supplied.
func defaultBaseConfigPlist() *plistNode {
	root := newDictNode()

	acpi := root.ensureDict("ACPI")
	acpi.set("Add", newArrayNode())
	acpi.set("Delete", newArrayNode())
	acpi.set("Patch", newArrayNode())
	acpiQuirks := acpi.ensureDict("Quirks")
	acpiQuirks.set("FadtEnableReset", newBoolNode(false))
	acpiQuirks.set("NormalizeHeaders", newBoolNode(false))
	acpiQuirks.set("RebaseRegions", newBoolNode(false))
	acpiQuirks.set("ResetHwSig", newBoolNode(false))
	acpiQuirks.set("ResetLogoStatus", newBoolNode(true))
	acpiQuirks.set("SyncTableIds", newBoolNode(false))

	booter := root.ensureDict("Booter")
	booter.set("MmioWhitelist", newArrayNode())
	booter.set("Patch", newArrayNode())
	bq := booter.ensureDict("Quirks")
	bq.set("AvoidRuntimeDefrag", newBoolNode(true))
	bq.set("FixupAppleEfiImages", newBoolNode(false))
	bq.set("RebuildAppleMemoryMap", newBoolNode(false))
	bq.set("SetupVirtualMap", newBoolNode(false))
	bq.set("SyncRuntimePermissions", newBoolNode(false))

	dp := root.ensureDict("DeviceProperties")
	dp.set("Add", newDictNode())
	dp.set("Delete", newDictNode())

	kernel := root.ensureDict("Kernel")
	kernel.set("Add", newArrayNode())
	kernel.set("Block", newArrayNode())
	emu := kernel.ensureDict("Emulate")
	emu.set("Cpuid1Data", newDataNode(nil))
	emu.set("Cpuid1Mask", newDataNode(nil))
	emu.set("DummyPowerManagement", newBoolNode(true))
	emu.set("MaxKernel", newStringNode(""))
	emu.set("MinKernel", newStringNode(""))
	kernel.set("Force", newArrayNode())
	kernel.set("Patch", newArrayNode())
	kq := kernel.ensureDict("Quirks")
	kq.set("ForceSecureBootScheme", newBoolNode(true))
	kq.set("ProvideCurrentCpuInfo", newBoolNode(true))
	kq.set("SetApfsTrimTimeout", newIntNode(-1))
	ks := kernel.ensureDict("Scheme")
	ks.set("CustomKernel", newBoolNode(false))
	ks.set("FuzzyMatch", newBoolNode(true))
	ks.set("KernelArch", newStringNode("Auto"))
	ks.set("KernelCache", newStringNode("Auto"))

	misc := root.ensureDict("Misc")
	boot := misc.ensureDict("Boot")
	boot.set("ConsoleAttributes", newIntNode(0))
	boot.set("HibernateMode", newStringNode("None"))
	boot.set("HideAuxiliary", newBoolNode(false))
	boot.set("PickerAttributes", newIntNode(17))
	boot.set("PickerAudioAssist", newBoolNode(false))
	boot.set("PickerMode", newStringNode("Builtin"))
	boot.set("PickerVariant", newStringNode(DefaultPickerVariant))
	boot.set("PollAppleHotKeys", newBoolNode(true))
	boot.set("ShowPicker", newBoolNode(false))
	boot.set("TakeoffDelay", newIntNode(0))
	boot.set("Timeout", newIntNode(5))
	dbg := misc.ensureDict("Debug")
	dbg.set("AppleDebug", newBoolNode(false))
	dbg.set("ApplePanic", newBoolNode(false))
	dbg.set("DisableWatchDog", newBoolNode(false))
	dbg.set("Target", newIntNode(3))
	misc.set("Entries", newArrayNode())
	sec := misc.ensureDict("Security")
	sec.set("AllowSetDefault", newBoolNode(true))
	sec.set("AuthRestart", newBoolNode(false))
	sec.set("DmgLoading", newStringNode("Signed"))
	sec.set("ExposeSensitiveData", newIntNode(6))
	sec.set("ScanPolicy", newIntNode(0))
	sec.set("SecureBootModel", newStringNode("Disabled"))
	sec.set("Vault", newStringNode("Optional"))
	misc.set("Tools", newArrayNode())

	nvram := root.ensureDict("NVRAM")
	nvAdd := nvram.ensureDict("Add", AppleNVRAMGUID)
	nvAdd.set("boot-args", newStringNode(DefaultBootArgs))
	nvAdd.set("csr-active-config", newDataNode([]byte{0, 0, 0, 0}))
	nvAdd.set("run-efi-updater", newStringNode("No"))
	nvram.ensureDict("Delete").set(AppleNVRAMGUID, newArrayNode(
		newStringNode("boot-args"),
		newStringNode("csr-active-config"),
	))
	nvram.set("LegacyOverwrite", newBoolNode(false))
	nvram.set("WriteFlash", newBoolNode(true))

	pi := root.ensureDict("PlatformInfo")
	pi.set("Automatic", newBoolNode(true))
	pi.set("CustomMemory", newBoolNode(false))
	gen := pi.ensureDict("Generic")
	gen.set("AdviseFeatures", newBoolNode(false))
	gen.set("MLB", newStringNode(""))
	gen.set("ProcessorType", newIntNode(0))
	gen.set("ROM", newDataNode(make([]byte, 6)))
	gen.set("SpoofVendor", newBoolNode(true))
	gen.set("SystemProductName", newStringNode("iMac20,1"))
	gen.set("SystemSerialNumber", newStringNode(""))
	gen.set("SystemUUID", newStringNode(""))
	pi.set("UpdateDataHub", newBoolNode(true))
	pi.set("UpdateNVRAM", newBoolNode(true))
	pi.set("UpdateSMBIOS", newBoolNode(true))
	pi.set("UpdateSMBIOSMode", newStringNode("Create"))

	uefi := root.ensureDict("UEFI")
	apfs := uefi.ensureDict("APFS")
	apfs.set("EnableJumpstart", newBoolNode(true))
	apfs.set("HideVerbose", newBoolNode(true))
	apfs.set("JumpstartHotPlug", newBoolNode(false))
	apfs.set("MinDate", newIntNode(-1))
	apfs.set("MinVersion", newIntNode(-1))
	aud := uefi.ensureDict("Audio")
	aud.set("AudioDevice", newStringNode(""))
	aud.set("AudioOutMask", newIntNode(-1))
	aud.set("AudioSupport", newBoolNode(true))
	aud.set("PlayChime", newStringNode("Auto"))
	uefi.set("ConnectDrivers", newBoolNode(true))
	uefi.set("Drivers", newArrayNode())
	inp := uefi.ensureDict("Input")
	inp.set("KeyFiltering", newBoolNode(false))
	inp.set("KeyForgetThreshold", newIntNode(5))
	inp.set("KeySupport", newBoolNode(true))
	inp.set("KeySupportMode", newStringNode("Auto"))
	inp.set("KeySwap", newBoolNode(false))
	inp.set("PointerSupport", newBoolNode(false))
	inp.set("PointerSupportMode", newStringNode(""))
	inp.set("TimerResolution", newIntNode(50000))
	out := uefi.ensureDict("Output")
	out.set("ProvideConsoleGop", newBoolNode(true))
	out.set("Resolution", newStringNode(""))
	uefi.set("ReservedMemory", newArrayNode())

	return root
}
