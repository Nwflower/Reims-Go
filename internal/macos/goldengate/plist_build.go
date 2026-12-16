package goldengate

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

type plistNode struct {
	kind  string // "dict", "array", "string", "integer", "data", "bool"
	str   string
	num   int64
	bval  bool
	data  []byte
	keys  []string
	dict  map[string]*plistNode
	array []*plistNode
}

func plistString(s string) *plistNode { return &plistNode{kind: "string", str: s} }
func plistInt(n int64) *plistNode     { return &plistNode{kind: "integer", num: n} }
func plistBool(b bool) *plistNode     { return &plistNode{kind: "bool", bval: b} }
func plistData(d []byte) *plistNode   { return &plistNode{kind: "data", data: bytes.Clone(d)} }
func plistArray(items ...*plistNode) *plistNode {
	return &plistNode{kind: "array", array: items}
}
func plistDict() *plistNode {
	return &plistNode{kind: "dict", dict: map[string]*plistNode{}}
}

func (n *plistNode) set(k string, v *plistNode) {
	if n.dict == nil {
		n.dict = map[string]*plistNode{}
	}
	if _, exists := n.dict[k]; !exists {
		n.keys = append(n.keys, k)
	}
	n.dict[k] = v
}

func (n *plistNode) del(k string) {
	if n.dict == nil {
		return
	}
	delete(n.dict, k)
	for i, key := range n.keys {
		if key == k {
			n.keys = append(n.keys[:i], n.keys[i+1:]...)
			break
		}
	}
}

func (n *plistNode) getDict(k string) *plistNode {
	if n.dict != nil {
		if ch, ok := n.dict[k]; ok && ch.kind == "dict" {
			return ch
		}
	}
	ch := plistDict()
	n.set(k, ch)
	return ch
}

func (n *plistNode) getArray(k string) *plistNode {
	if n.dict != nil {
		if ch, ok := n.dict[k]; ok && ch.kind == "array" {
			return ch
		}
	}
	ch := plistArray()
	n.set(k, ch)
	return ch
}

func parsePlistXML(src []byte) (*plistNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(src))
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil, fmt.Errorf("empty plist")
		}
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "dict" {
			return decodePlistDict(dec)
		}
	}
}

func decodePlistValue(dec *xml.Decoder, start xml.StartElement) (*plistNode, error) {
	switch start.Name.Local {
	case "dict":
		return decodePlistDict(dec)
	case "array":
		arr := plistArray()
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := decodePlistValue(dec, t)
				if err != nil {
					return nil, err
				}
				arr.array = append(arr.array, v)
			case xml.EndElement:
				if t.Name.Local == "array" {
					return arr, nil
				}
			}
		}
	case "string":
		s, err := readElemText(dec, "string")
		return plistString(s), err
	case "integer":
		s, err := readElemText(dec, "integer")
		if err != nil {
			return nil, err
		}
		v, _ := strconv.ParseInt(strings.TrimSpace(s), 0, 64)
		return plistInt(v), nil
	case "data":
		s, err := readElemText(dec, "data")
		if err != nil {
			return nil, err
		}
		raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		return plistData(raw), err
	case "true":
		_, _ = readElemText(dec, "true")
		return plistBool(true), nil
	case "false":
		_, _ = readElemText(dec, "false")
		return plistBool(false), nil
	default:
		_, err := readElemText(dec, start.Name.Local)
		return plistString(""), err
	}
}

func decodePlistDict(dec *xml.Decoder) (*plistNode, error) {
	d := plistDict()
	curKey := ""
	hasKey := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "key" {
				k, err := readElemText(dec, "key")
				if err != nil {
					return nil, err
				}
				curKey = k
				hasKey = true
				continue
			}
			val, err := decodePlistValue(dec, t)
			if err != nil {
				return nil, err
			}
			if hasKey {
				d.set(curKey, val)
				hasKey = false
			}
		case xml.EndElement:
			if t.Name.Local == "dict" {
				return d, nil
			}
		}
	}
}

func readElemText(dec *xml.Decoder, endName string) (string, error) {
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.EndElement:
			if t.Name.Local == endName {
				return b.String(), nil
			}
		}
	}
}

func encodePlistXML(root *plistNode) []byte {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n")
	writePlistNode(&b, root, 0)
	b.WriteString("</plist>\n")
	return []byte(b.String())
}

func writePlistNode(b *strings.Builder, n *plistNode, depth int) {
	ind := strings.Repeat("\t", depth)
	switch n.kind {
	case "dict":
		if len(n.keys) == 0 {
			b.WriteString(ind + "<dict/>\n")
			return
		}
		b.WriteString(ind + "<dict>\n")
		for _, k := range n.keys {
			v := n.dict[k]
			b.WriteString(ind + "\t<key>")
			_ = xml.EscapeText(b, []byte(k))
			b.WriteString("</key>\n")
			writePlistNode(b, v, depth+1)
		}
		b.WriteString(ind + "</dict>\n")
	case "array":
		if len(n.array) == 0 {
			b.WriteString(ind + "<array/>\n")
			return
		}
		b.WriteString(ind + "<array>\n")
		for _, item := range n.array {
			writePlistNode(b, item, depth+1)
		}
		b.WriteString(ind + "</array>\n")
	case "string":
		b.WriteString(ind + "<string>")
		_ = xml.EscapeText(b, []byte(n.str))
		b.WriteString("</string>\n")
	case "integer":
		fmt.Fprintf(b, "%s<integer>%d</integer>\n", ind, n.num)
	case "bool":
		if n.bval {
			b.WriteString(ind + "<true/>\n")
		} else {
			b.WriteString(ind + "<false/>\n")
		}
	case "data":
		b.WriteString(ind + "<data>")
		b.WriteString(base64.StdEncoding.EncodeToString(n.data))
		b.WriteString("</data>\n")
	}
}

func kextPlistEntry(bundle, exe, minK, maxK, comment string) *plistNode {
	d := plistDict()
	d.set("Arch", plistString("x86_64"))
	d.set("BundlePath", plistString(bundle))
	d.set("Comment", plistString(comment))
	d.set("Enabled", plistBool(true))
	d.set("ExecutablePath", plistString(exe))
	d.set("MaxKernel", plistString(maxK))
	d.set("MinKernel", plistString(minK))
	d.set("PlistPath", plistString("Contents/Info.plist"))
	return d
}

func driverPlistEntry(path, comment string) *plistNode {
	d := plistDict()
	d.set("Arguments", plistString(""))
	d.set("Comment", plistString(comment))
	d.set("Enabled", plistBool(true))
	d.set("HideVerbose", plistBool(false))
	d.set("LoadEarly", plistBool(false))
	d.set("Path", plistString(path))
	return d
}

func clearWarningKeys(root *plistNode) {
	var warns []string
	for _, k := range root.keys {
		if strings.HasPrefix(k, "#WARNING") {
			warns = append(warns, k)
		}
	}
	sort.Strings(warns)
	for _, w := range warns {
		root.del(w)
	}
}

func clearStandardArrays(root *plistNode) {
	for sec, keys := range map[string][]string{
		"ACPI":   {"Add", "Delete", "Patch"},
		"Booter": {"MmioWhitelist", "Patch"},
		"Kernel": {"Add", "Block", "Force", "Patch"},
		"Misc":   {"Entries", "Tools"},
	} {
		s := root.getDict(sec)
		for _, k := range keys {
			s.set(k, plistArray())
		}
	}
}
