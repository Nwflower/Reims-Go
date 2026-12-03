package opencore

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"strings"
)

const amdManagedComment = "Reims-Go AMD: "

// AMDConfigState 只记录本功能接管的字段；身份、语言和其他扩展保持原值。
type AMDConfigState struct {
	Original map[string]string `json:"original"`
}

func plistElement(src []byte, path string) (*xmlElem, error) {
	root, err := parsePlistTree(src)
	if err != nil {
		return nil, err
	}
	e := findRootDict(root)
	for _, key := range strings.Split(path, "/") {
		_, e = dictLookup(e, key)
		if e == nil {
			return nil, nil
		}
	}
	return e, nil
}

func plistRaw(src []byte, path string) (string, error) {
	e, err := plistElement(src, path)
	if err != nil || e == nil {
		return "", err
	}
	return string(src[e.start:e.end]), nil
}

func setPlistRaw(src []byte, path, value string) ([]byte, error) {
	parts := strings.Split(path, "/")
	root, err := parsePlistTree(src)
	if err != nil {
		return nil, err
	}
	dict := findRootDict(root)
	for _, key := range parts[:len(parts)-1] {
		_, dict = dictLookup(dict, key)
		if dict == nil || dict.name != "dict" {
			return nil, fmt.Errorf("OpenCore missing dictionary %s", path)
		}
	}
	key := parts[len(parts)-1]
	k, v := dictLookup(dict, key)
	if v != nil {
		if value == "" {
			return applyBytePatches(src, []bytePatch{{k.start, v.end, nil}}), nil
		}
		return applyBytePatches(src, []bytePatch{{v.start, v.end, []byte(value)}}), nil
	}
	if value == "" {
		return src, nil
	}
	entry := "<key>" + xmlEscape(key) + "</key>" + value
	if dict.selfClosing {
		return applyBytePatches(src, []bytePatch{{dict.start, dict.end, []byte("<dict>" + entry + "</dict>")}}), nil
	}
	return applyBytePatches(src, []bytePatch{{dict.contentEnd, dict.contentEnd, []byte(entry)}}), nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func plistString(s string) string { return "<string>" + xmlEscape(s) + "</string>" }

func arrayItems(src []byte, path string) ([]string, error) {
	e, err := plistElement(src, path)
	if err != nil {
		return nil, err
	}
	if e == nil || e.name != "array" {
		return nil, fmt.Errorf("OpenCore missing array %s", path)
	}
	items := make([]string, 0, len(e.children))
	for _, child := range e.children {
		items = append(items, string(src[child.start:child.end]))
	}
	return items, nil
}

func itemString(item, key string) string {
	root, err := parsePlistTree([]byte(item))
	if err != nil {
		return ""
	}
	_, v := dictLookup(findRootDict(root), key)
	if v == nil {
		return ""
	}
	return v.text
}

// ConfigureAMD 将 AMDHV 和 AMD Vanilla 补丁应用到 OpenCore，或恢复被接管字段。
// patches 来自当次查询的最新 AMD Vanilla 提交，不内嵌固定版本的补丁。
func ConfigureAMD(src, patches []byte, cpus int, enabled bool, saved AMDConfigState) ([]byte, AMDConfigState, error) {
	adds, err := arrayItems(src, "Kernel/Add")
	if err != nil {
		return nil, saved, err
	}
	owned := false
	for _, item := range adds {
		comment := itemString(item, "Comment")
		bundle := strings.ToLower(itemString(item, "BundlePath"))
		if strings.HasPrefix(comment, amdManagedComment) && bundle == "amdhv.kext" {
			owned = true
		} else if enabled && (bundle == "amdhv.kext" || strings.Contains(bundle, "ryzenhv") || strings.Contains(bundle, "ryzenhypervisor")) {
			return nil, saved, fmt.Errorf("OpenCore already contains an unmanaged hypervisor extension: %s", bundle)
		}
	}
	if !owned && !enabled {
		return src, saved, nil
	}
	if owned && len(saved.Original) == 0 {
		return nil, saved, fmt.Errorf("AMDHV rollback state is missing; restore the OpenCore backup before continuing")
	}
	if !owned {
		saved = AMDConfigState{Original: map[string]string{}}
	}
	out := append([]byte(nil), src...)
	for _, path := range []string{"Kernel/Add", "Kernel/Patch", "Kernel/Block"} {
		items, err := arrayItems(out, path)
		if err != nil {
			return nil, saved, err
		}
		var keep []string
		for _, item := range items {
			if !strings.HasPrefix(itemString(item, "Comment"), amdManagedComment) {
				keep = append(keep, item)
			}
		}
		out, err = setPlistRaw(out, path, "<array>"+strings.Join(keep, "\n")+"</array>")
		if err != nil {
			return nil, saved, err
		}
	}
	setOwned := func(path, value string) error {
		if _, ok := saved.Original[path]; !ok {
			original, err := plistRaw(out, path)
			if err != nil {
				return err
			}
			saved.Original[path] = original
		}
		var err error
		out, err = setPlistRaw(out, path, value)
		return err
	}
	if !enabled {
		for path, value := range saved.Original {
			// 启用后新增的语言和用户引导参数不能被回退覆盖。
			if strings.HasPrefix(path, "NVRAM/Delete/") {
				if !strings.Contains(value, plistString("boot-args")) {
					items, err := arrayItems(out, path)
					if err != nil {
						return nil, saved, err
					}
					var keep []string
					for _, item := range items {
						if item != plistString("boot-args") {
							keep = append(keep, item)
						}
					}
					value = "<array>" + strings.Join(keep, "") + "</array>"
				} else {
					continue
				}
			} else if strings.HasSuffix(path, "/boot-args") {
				current, err := plistElement(out, path)
				if err != nil || current == nil {
					return nil, saved, fmt.Errorf("missing AMDHV boot-args during rollback")
				}
				var keep []string
				for _, arg := range strings.Fields(current.text) {
					if (arg != "amdhv_enable_svm=1" && arg != "amdhv_hv=1") || strings.Contains(value, arg) {
						keep = append(keep, arg)
					}
				}
				value = plistString(strings.Join(keep, " "))
			}
			out, err = setPlistRaw(out, path, value)
			if err != nil {
				return nil, saved, err
			}
		}
		return out, AMDConfigState{}, nil
	}
	if cpus < 1 || cpus > 255 {
		return nil, saved, fmt.Errorf("AMD core-count patches require 1..255 virtual CPUs")
	}
	values := map[string]string{
		"Kernel/Emulate/Cpuid1Data":           "<data>AAAAAAAAAAAAAAAAAAAAAA==</data>",
		"Kernel/Emulate/Cpuid1Mask":           "<data>AAAAAAAAAAAAAAAAAAAAAA==</data>",
		"Kernel/Emulate/DummyPowerManagement": "<true/>",
		"Kernel/Quirks/ProvideCurrentCpuInfo": "<true/>",
	}
	for path, value := range values {
		if err := setOwned(path, value); err != nil {
			return nil, saved, err
		}
	}
	bootPath := "NVRAM/Add/" + AppleNVRAMGUID + "/boot-args"
	boot, err := plistElement(out, bootPath)
	if err != nil || boot == nil || boot.name != "string" {
		return nil, saved, fmt.Errorf("OpenCore boot-args must be a string")
	}
	args := strings.Fields(boot.text)
	for _, flag := range []string{"amdhv_enable_svm=1", "amdhv_hv=1"} {
		found := false
		for _, arg := range args {
			found = found || arg == flag
			if strings.HasPrefix(arg, strings.Split(flag, "=")[0]+"=") && arg != flag {
				return nil, saved, fmt.Errorf("conflicting AMDHV boot argument %s", arg)
			}
		}
		if !found {
			args = append(args, flag)
		}
	}
	if err := setOwned(bootPath, plistString(strings.Join(args, " "))); err != nil {
		return nil, saved, err
	}
	deletePath := "NVRAM/Delete/" + AppleNVRAMGUID
	del, err := arrayItems(out, deletePath)
	if err != nil {
		return nil, saved, err
	}
	hasBoot := false
	for _, item := range del {
		hasBoot = hasBoot || item == plistString("boot-args")
	}
	if !hasBoot {
		del = append(del, plistString("boot-args"))
	}
	if err := setOwned(deletePath, "<array>"+strings.Join(del, "")+"</array>"); err != nil {
		return nil, saved, err
	}
	upstream, err := arrayItems(patches, "Kernel/Patch")
	if err != nil || len(upstream) == 0 {
		return nil, saved, fmt.Errorf("AMD Vanilla has no Kernel/Patch entries: %w", err)
	}
	var managed []string
	corePatches := 0
	for _, item := range upstream {
		data := []byte(item)
		comment := itemString(item, "Comment")
		if strings.Contains(comment, "cpuid_cores_per_package") {
			repl, err := plistElement(data, "Replace")
			if err != nil || repl == nil || repl.name != "data" {
				return nil, saved, fmt.Errorf("AMD Vanilla core-count patch has no replacement")
			}
			raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(repl.text), ""))
			if err != nil || len(raw) < 2 || raw[0] < 0xb8 || raw[0] > 0xbf {
				return nil, saved, fmt.Errorf("unsupported AMD Vanilla core-count patch format")
			}
			raw[1] = byte(cpus)
			data, err = setPlistRaw(data, "Replace", "<data>"+base64.StdEncoding.EncodeToString(raw)+"</data>")
			if err != nil {
				return nil, saved, err
			}
			corePatches++
		}
		data, err = setPlistRaw(data, "Comment", plistString(amdManagedComment+comment))
		if err != nil {
			return nil, saved, err
		}
		managed = append(managed, string(data))
	}
	if corePatches == 0 {
		return nil, saved, fmt.Errorf("AMD Vanilla core-count patches are missing")
	}
	basePatches, _ := arrayItems(out, "Kernel/Patch")
	out, err = setPlistRaw(out, "Kernel/Patch", "<array>"+strings.Join(append(basePatches, managed...), "\n")+"</array>")
	if err != nil {
		return nil, saved, err
	}
	baseAdds, _ := arrayItems(out, "Kernel/Add")
	kext := `<dict><key>Arch</key><string>x86_64</string><key>BundlePath</key><string>AMDHV.kext</string><key>Comment</key><string>Reims-Go AMD: AMDHV</string><key>Enabled</key><true/><key>ExecutablePath</key><string>Contents/MacOS/AMDHV</string><key>PlistPath</key><string>Contents/Info.plist</string><key>MinKernel</key><string></string><key>MaxKernel</key><string></string></dict>`
	out, err = setPlistRaw(out, "Kernel/Add", "<array>"+strings.Join(append(baseAdds, kext), "\n")+"</array>")
	if err != nil {
		return nil, saved, err
	}
	product, err := plistElement(out, "PlatformInfo/Generic/SystemProductName")
	if err != nil {
		return nil, saved, err
	}
	if product != nil && (product.text == "MacPro7,1" || product.text == "iMacPro1,1" || product.text == "MacPro6,1") {
		blocks, _ := arrayItems(out, "Kernel/Block")
		block := `<dict><key>Arch</key><string>x86_64</string><key>Comment</key><string>Reims-Go AMD: AppleIntelMCEReporter</string><key>Enabled</key><true/><key>Identifier</key><string>com.apple.driver.AppleIntelMCEReporter</string><key>MinKernel</key><string></string><key>MaxKernel</key><string></string><key>Strategy</key><string>Exclude</string></dict>`
		out, err = setPlistRaw(out, "Kernel/Block", "<array>"+strings.Join(append(blocks, block), "\n")+"</array>")
	}
	return out, saved, err
}
