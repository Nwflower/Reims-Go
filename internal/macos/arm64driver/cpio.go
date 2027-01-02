package arm64driver

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	ambrosiaConfigBase = "config-base.cpio"
	ambrosiaConfigFull = "Config-full.cpio"
	ambrosiaConfigLoad = "@0x120000000"
)

// CPIOEntry is one regular file inside a SVR4 newc (`070701`) CPIO archive.
type CPIOEntry struct {
	Name string
	Data []byte
	Mode uint32
}

// ReadNewcCPIO decodes a SVR4 newc (`070701`) CPIO archive into name -> bytes.
func ReadNewcCPIO(raw []byte) (map[string][]byte, error) {
	files := make(map[string][]byte)
	pos := 0
	for pos+110 <= len(raw) {
		magic := string(raw[pos : pos+6])
		if magic != "070701" {
			return nil, fmt.Errorf("unexpected CPIO magic %q at offset %d", magic, pos)
		}
		fileSize, err := strconv.ParseUint(string(raw[pos+54:pos+62]), 16, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid CPIO filesize at offset %d: %w", pos, err)
		}
		nameSize, err := strconv.ParseUint(string(raw[pos+94:pos+102]), 16, 64)
		if err != nil || nameSize == 0 {
			return nil, fmt.Errorf("invalid CPIO namesize at offset %d", pos)
		}
		nameStart := pos + 110
		nameEnd := nameStart + int(nameSize)
		if nameEnd > len(raw) {
			return nil, errors.New("truncated CPIO entry name")
		}
		name := strings.TrimSuffix(string(raw[nameStart:nameEnd]), "\x00")
		dataStart := (nameEnd + 3) &^ 3
		dataEnd := dataStart + int(fileSize)
		if dataEnd > len(raw) {
			return nil, errors.New("truncated CPIO entry data")
		}
		pos = (dataEnd + 3) &^ 3
		if name == "TRAILER!!!" {
			break
		}
		files[name] = append([]byte(nil), raw[dataStart:dataEnd]...)
	}
	return files, nil
}

// PackNewcCPIO encodes entries into a SVR4 newc (`070701`) CPIO archive.
func PackNewcCPIO(entries []CPIOEntry) []byte {
	var out bytes.Buffer
	writeEntry := func(ino uint32, e CPIOEntry) {
		nameBytes := append([]byte(e.Name), 0)
		nlink := uint32(1)
		if e.Mode == 0 && e.Name != "TRAILER!!!" {
			nlink = 0
		}
		fmt.Fprintf(&out, "070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
			ino, e.Mode, 0, 0, nlink, 0, uint32(len(e.Data)), 0, 0, 0, 0, uint32(len(nameBytes)), 0)
		out.Write(nameBytes)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
		out.Write(e.Data)
		for out.Len()%4 != 0 {
			out.WriteByte(0)
		}
	}
	for i, e := range entries {
		writeEntry(uint32(i+1), e)
	}
	writeEntry(0, CPIOEntry{Name: "TRAILER!!!"})
	return out.Bytes()
}

// extractKernelPatchXML extracts the raw `<dict>...</dict>` children inside
// `<key>Kernel</key><dict>...<key>Patch</key><array>...</array></dict>` from
// reims-restore's XML config.plist so binary <data> entries stay verbatim.
func extractKernelPatchXML(plistXML []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(plistXML))
	var depth int
	inKernel := false
	inPatch := false
	expectKernelDict := false
	expectPatchArray := false
	sawPatchKey := false
	var patchStart int64 = -1
	var patchEnd int64 = -1
	patchArrayDepth := -1

	for {
		offsetBefore := dec.InputOffset()
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("parse config.plist XML: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch {
			case t.Name.Local == "key" && depth == 3:
				var k string
				if err := dec.DecodeElement(&k, &t); err != nil {
					return "", err
				}
				depth--
				expectKernelDict = k == "Kernel"
			case t.Name.Local == "dict" && expectKernelDict:
				inKernel = true
				expectKernelDict = false
			case inKernel && t.Name.Local == "key" && depth == 4:
				var k string
				if err := dec.DecodeElement(&k, &t); err != nil {
					return "", err
				}
				depth--
				if k == "Patch" {
					sawPatchKey = true
					expectPatchArray = true
				} else {
					expectPatchArray = false
				}
			case inKernel && t.Name.Local == "array" && expectPatchArray:
				inPatch = true
				expectPatchArray = false
				patchArrayDepth = depth
				patchStart = dec.InputOffset()
			default:
				if expectKernelDict {
					expectKernelDict = false
				}
				if expectPatchArray {
					return "", errors.New("config.plist Kernel/Patch is not an array")
				}
			}
		case xml.EndElement:
			if inPatch && t.Name.Local == "array" && depth == patchArrayDepth {
				patchEnd = offsetBefore
				inPatch = false
			}
			if inKernel && t.Name.Local == "dict" && depth == 3 {
				inKernel = false
			}
			depth--
		}
	}
	if patchStart >= 0 && patchEnd >= patchStart && int(patchEnd) <= len(plistXML) {
		return strings.TrimSpace(string(plistXML[patchStart:patchEnd])), nil
	}
	if sawPatchKey {
		return "", errors.New("config.plist Kernel/Patch array could not be parsed")
	}
	return "", nil
}

const rosettaRefusalPatchXML = `<dict>
				<key>Identifier</key>
				<string>com.apple.kernel</string>
				<key>Find</key>
				<data>L3Vzci9saWJleGVjL3Jvc2V0dGEvcnVudGltZQA=</data>
				<key>Replace</key>
				<data>L3Vzci9saWJleGVjL3Jvc2V0dGEvcmVmdXNlZAA=</data>
				<key>Count</key>
				<integer>1</integer>
			</dict>`

func buildBaseConfigPlist(restorePatches string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Kernel</key>
	<dict>
		<key>Patch</key>
		<array>
`)
	if restorePatches != "" {
		b.WriteString("\t\t\t")
		b.WriteString(restorePatches)
		b.WriteByte('\n')
	}
	b.WriteString("\t\t\t")
	b.WriteString(rosettaRefusalPatchXML)
	b.WriteString(`
		</array>
	</dict>
</dict>
</plist>
`)
	return []byte(b.String())
}

func buildFullConfigPlist(restorePatches string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Graphics</key>
	<dict>
		<key>Driver</key>
		<string>Drivers/ReimsGraphics.elf</string>
		<key>DisplayNode</key>
		<array>
			<string>reims-display0</string>
			<string>reims-display1</string>
			<string>reims-display2</string>
			<string>reims-display3</string>
		</array>
	</dict>
	<key>Kernel</key>
	<dict>
		<key>ExportVtableDiscriminators</key>
		<array>
			<string>__ZTV25IOMobileFramebufferLegacy</string>
			<string>__ZTV26IOMobileFramebufferService</string>
			<string>__ZTV19IOMobileFramebuffer</string>
		</array>
		<key>Patch</key>
		<array>
`)
	if restorePatches != "" {
		b.WriteString("\t\t\t")
		b.WriteString(restorePatches)
		b.WriteByte('\n')
	}
	b.WriteString("\t\t\t")
	b.WriteString(rosettaRefusalPatchXML)
	b.WriteString(`
		</array>
		<key>Add</key>
		<array>
			<dict><key>BundlePath</key><string>Kexts/Graft.kext</string></dict>
			<dict><key>BundlePath</key><string>Kexts/ReimsGraphics.kext</string></dict>
			<dict><key>BundlePath</key><string>Kexts/RgfxGate.kext</string></dict>
		</array>
	</dict>
</dict>
</plist>
`)
	return []byte(b.String())
}

// AssembleAmbrosiaBundles reads config.cpio in vmDir, writes config-base.cpio
// (LocalPolicy + Rosetta patches for headless EACS first boot), and—when
// ReimsGraphics.elf and the ARM64e kexts exist in assetsDir—also writes
// Config-full.cpio for full Metal-accelerated desktop boot.
func AssembleAmbrosiaBundles(vmDir, assetsDir string) (basePath, fullPath string, err error) {
	restorePath := filepath.Join(vmDir, "config.cpio")
	raw, err := os.ReadFile(restorePath)
	if err != nil {
		return "", "", fmt.Errorf("read restore config.cpio: %w", err)
	}
	files, err := ReadNewcCPIO(raw)
	if err != nil {
		return "", "", err
	}
	restorePlist, ok := files["config.plist"]
	if !ok {
		return "", "", errors.New("restore config.cpio missing config.plist")
	}
	restorePatches, err := extractKernelPatchXML(restorePlist)
	if err != nil {
		return "", "", err
	}

	baseBytes := PackNewcCPIO([]CPIOEntry{{
		Name: "config.plist",
		Data: buildBaseConfigPlist(restorePatches),
		Mode: 0o100644,
	}})
	basePath = filepath.Join(vmDir, ambrosiaConfigBase)
	if err := atomicfile.Write(basePath, baseBytes, 0o600); err != nil {
		return "", "", err
	}

	if strings.TrimSpace(assetsDir) == "" {
		return basePath, "", nil
	}
	driverELFPath := filepath.Join(assetsDir, "ReimsGraphics.elf")
	driverELF, elfErr := os.ReadFile(driverELFPath)
	if elfErr != nil {
		return basePath, "", nil
	}

	kextSpecs := [][2]string{
		{"Graft-arm64e.kext", "Graft.kext"},
		{"ReimsGraphics.kext", "ReimsGraphics.kext"},
		{"RgfxGate.kext", "RgfxGate.kext"},
	}
	var kextEntries []CPIOEntry
	for _, spec := range kextSpecs {
		srcRoot := filepath.Join(assetsDir, spec[0])
		if _, err := os.Stat(srcRoot); err != nil {
			srcRoot = filepath.Join(assetsDir, "kexts", spec[0])
			if _, err := os.Stat(srcRoot); err != nil {
				return basePath, "", nil
			}
		}
		err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			rel, err := filepath.Rel(srcRoot, path)
			if err != nil {
				return err
			}
			arcName := "Kexts/" + spec[1] + "/" + filepath.ToSlash(rel)
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			mode := uint32(0o100644)
			if strings.Contains(arcName, "/Contents/MacOS/") {
				mode = 0o100755
			}
			kextEntries = append(kextEntries, CPIOEntry{Name: arcName, Data: data, Mode: mode})
			return nil
		})
		if err != nil {
			return "", "", err
		}
	}
	sort.Slice(kextEntries, func(i, j int) bool { return kextEntries[i].Name < kextEntries[j].Name })

	entries := make([]CPIOEntry, 0, 2+len(kextEntries))
	entries = append(entries,
		CPIOEntry{Name: "config.plist", Data: buildFullConfigPlist(restorePatches), Mode: 0o100644},
		CPIOEntry{Name: "Drivers/ReimsGraphics.elf", Data: driverELF, Mode: 0o100644},
	)
	entries = append(entries, kextEntries...)

	fullPath = filepath.Join(vmDir, ambrosiaConfigFull)
	if err := atomicfile.Write(fullPath, PackNewcCPIO(entries), 0o600); err != nil {
		return "", "", err
	}
	return basePath, fullPath, nil
}
