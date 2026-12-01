package goldengate

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var reimsKexts = [...]string{"Graft.kext", "RgfxGate.kext", "ReimsGraphics.kext"}

type plistElement struct {
	name     string
	text     string
	children []*plistElement
	start    int64
	endTag   int64
	end      int64
}

func readPlist(r io.Reader) (map[string]*plistElement, error) {
	decoder := xml.NewDecoder(r)
	root := &plistElement{}
	stack := []*plistElement{root}
	for {
		offset := decoder.InputOffset()
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		current := stack[len(stack)-1]
		switch token := token.(type) {
		case xml.StartElement:
			element := &plistElement{name: token.Name.Local, start: offset}
			current.children = append(current.children, element)
			stack = append(stack, element)
		case xml.EndElement:
			current.endTag = offset
			current.end = decoder.InputOffset()
			if len(current.children) > 0 && strings.TrimSpace(current.text) != "" {
				return nil, fmt.Errorf("unexpected text in plist <%s>", current.name)
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			switch current.name {
			case "", "plist", "dict", "array":
				if len(bytes.TrimSpace(token)) != 0 {
					return nil, fmt.Errorf("unexpected text in plist <%s>", current.name)
				}
			default:
				current.text += string(token)
			}
		}
	}
	if len(root.children) != 1 || root.children[0].name != "plist" || len(root.children[0].children) != 1 {
		return nil, errors.New("expected one plist root dictionary")
	}
	return root.children[0].children[0].dict()
}

func (element *plistElement) dict() (map[string]*plistElement, error) {
	if element == nil || element.name != "dict" || len(element.children)%2 != 0 {
		return nil, errors.New("expected a plist dictionary with key/value pairs")
	}
	result := make(map[string]*plistElement, len(element.children)/2)
	for i := 0; i < len(element.children); i += 2 {
		key, value := element.children[i], element.children[i+1]
		if key.name != "key" || len(key.children) != 0 || value.name == "key" {
			return nil, errors.New("invalid plist dictionary key/value pair")
		}
		if _, exists := result[key.text]; exists {
			return nil, fmt.Errorf("duplicate plist key %q", key.text)
		}
		result[key.text] = value
	}
	return result, nil
}

func InjectReimsKextsIntoConfigPlist(plistBytes []byte, minKernel, maxKernel string) ([]byte, bool, error) {
	config, err := readPlist(bytes.NewReader(plistBytes))
	if err != nil {
		return nil, false, err
	}
	kernel, err := config["Kernel"].dict()
	if err != nil {
		return nil, false, fmt.Errorf("OpenCore Kernel: %w", err)
	}
	add := kernel["Add"]
	if add == nil || add.name != "array" {
		return nil, false, errors.New("OpenCore Kernel.Add must be an array")
	}
	existing := make(map[string]int64)
	for _, element := range add.children {
		entry, err := element.dict()
		if err != nil {
			return nil, false, fmt.Errorf("OpenCore Kernel.Add: %w", err)
		}
		path := entry["BundlePath"]
		if path == nil || path.name != "string" || len(path.children) != 0 {
			return nil, false, errors.New("OpenCore Kernel.Add entry must have a BundlePath string")
		}
		if _, exists := existing[path.text]; !exists {
			existing[path.text] = element.start
		}
	}

	var result bytes.Buffer
	var last int64
	insertAt := add.endTag
	selfClosing := bytes.HasSuffix(plistBytes[add.start:add.endTag], []byte("/>"))
	if selfClosing {
		insertAt -= 2
		result.Write(plistBytes[:insertAt])
		result.WriteString(">\n")
		last = insertAt
	}
	for i, name := range reimsKexts {
		if _, exists := existing[name]; exists {
			continue
		}
		position := insertAt
		for _, next := range reimsKexts[i+1:] {
			if offset, exists := existing[next]; exists {
				position = offset
				break
			}
		}
		if position < last || (i > 0 && position <= existing[reimsKexts[i-1]]) {
			return nil, false, errors.New("OpenCore Kernel.Add has Reims kext dependencies out of order")
		}
		result.Write(plistBytes[last:position])
		result.WriteString("<dict>\n")
		for _, field := range [][2]string{
			{"Arch", "x86_64"}, {"BundlePath", name}, {"Comment", strings.TrimSuffix(name, ".kext")},
			{"ExecutablePath", "Contents/MacOS/" + strings.TrimSuffix(name, ".kext")},
			{"MaxKernel", maxKernel}, {"MinKernel", minKernel}, {"PlistPath", "Contents/Info.plist"},
		} {
			fmt.Fprintf(&result, "\t<key>%s</key><string>", field[0])
			if err := xml.EscapeText(&result, []byte(field[1])); err != nil {
				return nil, false, err
			}
			result.WriteString("</string>\n")
		}
		result.WriteString("\t<key>Enabled</key><true/>\n</dict>\n")
		last = position
	}
	if result.Len() == 0 {
		return plistBytes, false, nil
	}
	if selfClosing {
		result.WriteString("</array>")
		last = add.endTag
	}
	result.Write(plistBytes[last:])
	return result.Bytes(), true, nil
}

func EnsureAPFSConfigInPlist(plistBytes []byte, hasAPFSDriver bool) ([]byte, bool, error) {
	if !hasAPFSDriver {
		return plistBytes, false, nil
	}
	config, err := readPlist(bytes.NewReader(plistBytes))
	if err != nil {
		return nil, false, err
	}
	uefi, err := config["UEFI"].dict()
	if err != nil {
		return nil, false, fmt.Errorf("OpenCore UEFI: %w", err)
	}
	apfs, err := uefi["APFS"].dict()
	if err != nil {
		return nil, false, fmt.Errorf("OpenCore UEFI.APFS: %w", err)
	}
	drivers := uefi["Drivers"]
	if drivers == nil || drivers.name != "array" {
		return nil, false, errors.New("OpenCore UEFI.Drivers must be an array")
	}

	type edit struct {
		start, end int64
		value      string
	}
	var edits []edit
	insert := func(element *plistElement, value string) {
		if element.endTag == element.end {
			edits = append(edits, edit{element.endTag - 2, element.end, ">" + value + "</" + element.name + ">"})
			return
		}
		edits = append(edits, edit{element.endTag, element.endTag, value})
	}
	switch global := apfs["GlobalConnect"]; {
	case global == nil:
		insert(uefi["APFS"], "<key>GlobalConnect</key><true/>\n")
	case global.name == "false":
		edits = append(edits, edit{global.start, global.end, "<true/>"})
	case global.name != "true":
		return nil, false, errors.New("OpenCore UEFI.APFS.GlobalConnect must be a boolean")
	}

	found := false
	for _, element := range drivers.children {
		entry, err := element.dict()
		if err != nil {
			return nil, false, fmt.Errorf("OpenCore UEFI.Drivers: %w", err)
		}
		if path := entry["Path"]; path == nil || path.name != "string" || !strings.EqualFold(path.text, "apfs.efi") {
			continue
		}
		found = true
		switch enabled := entry["Enabled"]; {
		case enabled == nil:
			insert(element, "<key>Enabled</key><true/>\n")
		case enabled.name == "false":
			edits = append(edits, edit{enabled.start, enabled.end, "<true/>"})
		case enabled.name != "true":
			return nil, false, errors.New("OpenCore apfs.efi Enabled must be a boolean")
		}
		break
	}
	if !found {
		insert(drivers, `<dict>
	<key>Arguments</key><string></string>
	<key>Comment</key><string>APFS driver</string>
	<key>Enabled</key><true/>
	<key>LoadEarly</key><false/>
	<key>Path</key><string>apfs.efi</string>
</dict>
`)
	}
	if len(edits) == 0 {
		return plistBytes, false, nil
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.start, b.start) })
	var result bytes.Buffer
	var last int64
	for _, edit := range edits {
		result.Write(plistBytes[last:edit.start])
		result.WriteString(edit.value)
		last = edit.end
	}
	result.Write(plistBytes[last:])
	return result.Bytes(), true, nil
}

// EnsureAPFSConfigInEFI enables APFS support when the EFI tree provides apfs.efi.
func EnsureAPFSConfigInEFI(efiRoot string) error {
	oc := filepath.Join(efiRoot, "EFI", "OC")
	driver, err := os.Stat(filepath.Join(oc, "Drivers", "apfs.efi"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !driver.Mode().IsRegular() {
		return nil
	}
	config := filepath.Join(oc, "config.plist")
	original, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	updated, changed, err := EnsureAPFSConfigInPlist(original, true)
	if err != nil || !changed {
		return err
	}
	return writeAtomic(config, func(w io.Writer) error {
		_, err := w.Write(updated)
		return err
	})
}

func StageReimsKextsToEFI(efiRoot, prebuiltKextsDir string) (err error) {
	for _, name := range reimsKexts {
		if _, err := requirePath(filepath.Join(prebuiltKextsDir, name), true); err != nil {
			return err
		}
	}
	oc := filepath.Join(efiRoot, "EFI", "OC")
	config := filepath.Join(oc, "config.plist")
	original, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	updated, changed, err := InjectReimsKextsIntoConfigPlist(original, "27.0.0", "27.99.99")
	if err != nil {
		return err
	}
	apfs, err := os.Stat(filepath.Join(oc, "Drivers", "apfs.efi"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	updated, apfsChanged, err := EnsureAPFSConfigInPlist(updated, apfs != nil && apfs.Mode().IsRegular())
	if err != nil {
		return err
	}

	stage, err := os.MkdirTemp(oc, ".reims-kexts-*")
	if err != nil {
		return err
	}
	var rollback CleanupStack
	defer func() {
		if err != nil {
			if rollbackErr := rollback.Rollback(); rollbackErr != nil {
				err = errors.Join(err, rollbackErr)
				return
			}
		}
		err = errors.Join(err, os.RemoveAll(stage))
	}()
	for _, name := range reimsKexts {
		if err := os.CopyFS(filepath.Join(stage, name), os.DirFS(filepath.Join(prebuiltKextsDir, name))); err != nil {
			return err
		}
	}

	kexts := filepath.Join(oc, "Kexts")
	if err := os.Mkdir(kexts, 0o755); err == nil {
		rollback.Push(func() error { return os.Remove(kexts) })
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	for _, name := range reimsKexts {
		dst := filepath.Join(kexts, name)
		backup := filepath.Join(stage, "old-"+name)
		if err := os.Rename(dst, backup); err == nil {
			rollback.Push(func() error { return os.Rename(backup, dst) })
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(filepath.Join(stage, name), dst); err != nil {
			return err
		}
		rollback.Push(func() error { return os.RemoveAll(dst) })
	}
	if !changed && !apfsChanged {
		return nil
	}
	return writeAtomic(config, func(w io.Writer) error {
		_, err := w.Write(updated)
		return err
	})
}

func ValidateEFITree(efiRoot string) error {
	for _, rel := range []string{"EFI/BOOT/BOOTx64.efi", "EFI/OC/OpenCore.efi", "EFI/OC/config.plist"} {
		if _, err := requirePath(filepath.Join(efiRoot, filepath.FromSlash(rel)), false); err != nil {
			return err
		}
	}
	_, err := requirePath(filepath.Join(efiRoot, "EFI", "OC", "Kexts", "HaoExec.kext"), true)
	return err
}
