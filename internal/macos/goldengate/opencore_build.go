package goldengate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
)

type ggKernelPatchJSON struct {
	Arch        string `json:"Arch"`
	Base        string `json:"Base"`
	Comment     string `json:"Comment"`
	Count       int64  `json:"Count"`
	Enabled     bool   `json:"Enabled"`
	Find        string `json:"Find"`
	Identifier  string `json:"Identifier"`
	Limit       int64  `json:"Limit"`
	Mask        string `json:"Mask"`
	MaxKernel   string `json:"MaxKernel"`
	MinKernel   string `json:"MinKernel"`
	Replace     string `json:"Replace"`
	ReplaceMask string `json:"ReplaceMask"`
	Skip        int64  `json:"Skip"`
}

var builtinENOTTYPatch = ggKernelPatchJSON{
	Arch:       "x86_64",
	Comment:    "Fix getattrlist ENOTTY for HFS+ disk images on QEMU (Darwin 27)",
	Count:      1,
	Enabled:    true,
	Find:       "48c785b0fcffff000000006641837e72107555488d95b0fcffffbe21412040",
	Identifier: "kernel",
	MinKernel:  "27.0.0",
	MaxKernel:  "27.99.99",
	Replace:    "48c785b0fcffff000000006641837e7210eb55488d95b0fcffffbe21412040",
}

// builtinAppleAccountPatches swap kern.hv_vmm_present with hibernatecount so
// macOS reports kern.hv_vmm_present=0 to Apple Account / iCloud auth daemons.
var builtinAppleAccountPatches = []ggKernelPatchJSON{
	{
		Arch:       "x86_64",
		Comment:    "Reims Apple Account compatibility counter",
		Count:      1,
		Enabled:    true,
		Find:       "68696265726e61746568696472656164790068696265726e617465636f756e7400",
		Identifier: "kernel",
		MinKernel:  "24.0.0",
		MaxKernel:  "27.99.99",
		Replace:    "68696265726e61746568696472656164790068765f766d6d5f70726573656e7400",
	},
	{
		Arch:       "x86_64",
		Comment:    "Reims Apple Account virtual-machine query",
		Count:      1,
		Enabled:    true,
		Find:       "626f6f742073657373696f6e20555549440068765f766d6d5f70726573656e7400",
		Identifier: "kernel",
		MinKernel:  "24.0.0",
		MaxKernel:  "27.99.99",
		Replace:    "626f6f742073657373696f6e20555549440068696265726e617465636f756e7400",
	},
}

type ggKextSpec struct {
	bundle, exe, minK, maxK, comment string
}

var canonicalGGKexts = []ggKextSpec{
	{"Lilu.kext", "Contents/MacOS/Lilu", "25.0.0", "27.99.99", "Lilu Golden Gate patcher"},
	{"VirtualSMC.kext", "Contents/MacOS/VirtualSMC", "20.0.0", "", "VirtualSMC software SMC"},
	{"RestrictEvents.kext", "Contents/MacOS/RestrictEvents", "25.0.0", "27.99.99", "RestrictEvents Golden Gate support"},
	{"CryptexFixup.kext", "Contents/MacOS/CryptexFixup", "27.0.0", "27.99.99", "CryptexFixup Golden Gate support"},
	{"IntelCommpage.kext", "Contents/MacOS/IntelCommpage", "27.0.0", "27.99.99", "IntelCommpage Golden Gate support"},
	{"HaoExec.kext", "Contents/MacOS/HaoExec", "27.0.0", "27.99.99", "HaoExec Golden Gate support"},
	{"Graft.kext", "Contents/MacOS/Graft", "20.0.0", "", "Binds and routes the owned guest kexts"},
	{"ReimsGraphics.kext", "Contents/MacOS/ReimsGraphics", "20.0.0", "", "The reims-graphics display, accelerator and device control"},
	{"RgfxGate.kext", "Contents/MacOS/RgfxGate", "20.0.0", "", "Installs the reims-graphics Metal bundle and admits it"},
	{"RgfxPointerFix.kext", "Contents/MacOS/RgfxPointerFix", "20.0.0", "", "ReimsGraphics scroll wheel pointer fix"},
}

func buildFinalGoldenGatePlist(sampleXML []byte, kextsDir, driversDir string, patches []ggKernelPatchJSON, macAddr, resolution string) ([]byte, error) {
	root, err := parsePlistXML(sampleXML)
	if err != nil {
		return nil, err
	}
	clearWarningKeys(root)
	clearStandardArrays(root)

	devAdd := root.getDict("DeviceProperties").getDict("Add")
	*devAdd = *plistDict()
	pci := plistDict()
	pci.set("built-in", plistData([]byte{0x01}))
	devAdd.set("PciRoot(0x0)/Pci(0x3,0x0)", pci)
	root.getDict("DeviceProperties").set("Delete", plistDict())

	bQuirks := root.getDict("Booter").getDict("Quirks")
	bQuirks.set("EnableWriteUnprotector", plistBool(false))
	bQuirks.set("RebuildAppleMemoryMap", plistBool(true))
	bQuirks.set("SyncRuntimePermissions", plistBool(true))

	kernel := root.getDict("Kernel")
	kernel.getDict("Emulate").set("DummyPowerManagement", plistBool(true))
	kQuirks := kernel.getDict("Quirks")
	kQuirks.set("AppleXcpmExtraMsrs", plistBool(true))
	kQuirks.set("DisableLinkeditJettison", plistBool(true))
	kQuirks.set("ForceSecureBootScheme", plistBool(false))

	kextEntries := plistArray()
	for _, spec := range canonicalGGKexts {
		if info, err := os.Stat(filepath.Join(kextsDir, spec.bundle)); err == nil && info.IsDir() {
			kextEntries.array = append(kextEntries.array, kextPlistEntry(spec.bundle, spec.exe, spec.minK, spec.maxK, spec.comment))
		}
	}
	kernel.set("Add", kextEntries)

	combinedPatches := make([]ggKernelPatchJSON, 0, len(patches)+1+len(builtinAppleAccountPatches))
	seenPatchKeys := make(map[string]bool, len(patches))
	patchKey := func(p ggKernelPatchJSON) string {
		return strings.ToLower(strings.TrimSpace(p.Find)) + ":" + strings.ToLower(strings.TrimSpace(p.Replace))
	}
	for _, p := range patches {
		if p.Enabled {
			combinedPatches = append(combinedPatches, p)
			seenPatchKeys[patchKey(p)] = true
		}
	}
	for _, bp := range append([]ggKernelPatchJSON{builtinENOTTYPatch}, builtinAppleAccountPatches...) {
		if !seenPatchKeys[patchKey(bp)] {
			combinedPatches = append(combinedPatches, bp)
			seenPatchKeys[patchKey(bp)] = true
		}
	}
	patchNodes := plistArray()
	for i, p := range combinedPatches {
		findBytes, replBytes, maskBytes, replMaskBytes, err := decodeKernelPatch(p)
		if err != nil {
			return nil, fmt.Errorf("invalid kernel patch #%d (%s): %w", i, p.Comment, err)
		}
		d := plistDict()
		d.set("Arch", plistString(p.Arch))
		d.set("Base", plistString(p.Base))
		d.set("Comment", plistString(p.Comment))
		d.set("Count", plistInt(p.Count))
		d.set("Enabled", plistBool(p.Enabled))
		d.set("Find", plistData(findBytes))
		d.set("Identifier", plistString(p.Identifier))
		d.set("Limit", plistInt(p.Limit))
		d.set("Mask", plistData(maskBytes))
		d.set("MaxKernel", plistString(p.MaxKernel))
		d.set("MinKernel", plistString(p.MinKernel))
		d.set("Replace", plistData(replBytes))
		d.set("ReplaceMask", plistData(replMaskBytes))
		d.set("Skip", plistInt(p.Skip))
		patchNodes.array = append(patchNodes.array, d)
	}
	kernel.set("Patch", patchNodes)

	misc := root.getDict("Misc")
	mBoot := misc.getDict("Boot")
	mBoot.set("HideAuxiliary", plistBool(false))
	mBoot.set("ShowPicker", plistBool(false))
	mBoot.set("Timeout", plistInt(0))
	mDebug := misc.getDict("Debug")
	mDebug.set("AppleDebug", plistBool(true))
	mDebug.set("ApplePanic", plistBool(true))
	mDebug.set("DisplayLevel", plistInt(0x80000042))
	mDebug.set("Target", plistInt(75))
	misc.getDict("Serial").set("Init", plistBool(true))

	mSec := misc.getDict("Security")
	mSec.set("ScanPolicy", plistInt(0x301))
	mSec.set("SecureBootModel", plistString("Disabled"))
	mSec.set("DmgLoading", plistString("Any"))
	mSec.set("Vault", plistString("Optional"))

	const appleGUID = "7C436110-AB2A-4BBB-A880-FE41995C9F82"
	nvAdd := root.getDict("NVRAM").getDict("Add").getDict(appleGUID)
	// Omit -v/serial=3/debug=0x108 on normal desktop boots: synchronous UART logging
	// stalls every IntelCommpage/sandboxd event and turns a ~20s boot into 2+ minutes.
	nvAdd.set("boot-args", plistString("-lilubetaall -crypt_force_avx amfi_get_out_of_my_way=1 ipc_control_port_options=0 auxKCAtBoot=false"))
	nvAdd.set("csr-active-config", plistData([]byte{0x03, 0x08, 0x00, 0x00}))
	nvAdd.set("prev-lang:kbd", plistData([]byte("en:252")))
	nvAdd.set("run-efi-updater", plistString("No"))

	nvDel := root.getDict("NVRAM").getDict("Delete").getArray(appleGUID)
	nvDel.array = []*plistNode{plistString("boot-args"), plistString("csr-active-config")}

	id, idErr := opencore.GenerateSMBIOS("iMac20,1")
	romBytes := []byte{0x02, 'R', 'E', 'I', 'M', 'S'}
	if hw, hwErr := net.ParseMAC(macAddr); hwErr == nil && len(hw) == 6 {
		romBytes = []byte(hw)
	}
	plat := root.getDict("PlatformInfo")
	plat.set("Automatic", plistBool(true))
	plat.set("UpdateDataHub", plistBool(true))
	plat.set("UpdateNVRAM", plistBool(true))
	plat.set("UpdateSMBIOS", plistBool(true))
	gen := plat.getDict("Generic")
	gen.set("SystemProductName", plistString("iMac20,1"))
	if idErr == nil {
		gen.set("SystemSerialNumber", plistString(id.Serial))
		gen.set("MLB", plistString(id.MLB))
		gen.set("SystemUUID", plistString(id.UUID))
	} else {
		gen.set("SystemUUID", plistString(randomUpperUUID()))
	}
	gen.set("ROM", plistData(romBytes))

	uefi := root.getDict("UEFI")
	drivers := plistArray(
		driverPlistEntry("OpenRuntime.efi", "OpenRuntime"),
		driverPlistEntry("OpenPartitionDxe.efi", "Apple partition map support"),
		driverPlistEntry("OpenHfsPlus.efi", "OpenCore HFS+ driver"),
	)
	if _, err := os.Stat(filepath.Join(driversDir, "apfs.efi")); err == nil {
		drivers.array = append(drivers.array, driverPlistEntry("apfs.efi", "APFS driver (Golden Gate / local donor)"))
	}
	uefi.set("Drivers", drivers)
	if strings.TrimSpace(resolution) == "" {
		resolution = "1920x1080"
	}
	uefi.getDict("Output").set("Resolution", plistString(resolution))

	return encodePlistXML(root), nil
}

func decodeKernelPatch(p ggKernelPatchJSON) (find, repl, mask, replMask []byte, err error) {
	find, err = hex.DecodeString(strings.TrimSpace(p.Find))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("decode Find hex: %w", err)
	}
	repl, err = hex.DecodeString(strings.TrimSpace(p.Replace))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("decode Replace hex: %w", err)
	}
	mask, err = hex.DecodeString(strings.TrimSpace(p.Mask))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("decode Mask hex: %w", err)
	}
	replMask, err = hex.DecodeString(strings.TrimSpace(p.ReplaceMask))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("decode ReplaceMask hex: %w", err)
	}
	if len(find) == 0 {
		return nil, nil, nil, nil, errors.New("empty Find bytes")
	}
	if len(repl) != len(find) {
		return nil, nil, nil, nil, fmt.Errorf("Replace length (%d) does not match Find length (%d)", len(repl), len(find))
	}
	if len(mask) > 0 && len(mask) != len(find) {
		return nil, nil, nil, nil, fmt.Errorf("Mask length (%d) does not match Find length (%d)", len(mask), len(find))
	}
	if len(replMask) > 0 && len(replMask) != len(repl) {
		return nil, nil, nil, nil, fmt.Errorf("ReplaceMask length (%d) does not match Replace length (%d)", len(replMask), len(repl))
	}
	return find, repl, mask, replMask, nil
}

func parseKernelPatchesJSON(raw []byte) ([]ggKernelPatchJSON, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var patches []ggKernelPatchJSON
	if err := json.Unmarshal(raw, &patches); err != nil {
		return nil, fmt.Errorf("parse kernel-patches.json: %w", err)
	}
	for i, p := range patches {
		if !p.Enabled {
			continue
		}
		if _, _, _, _, err := decodeKernelPatch(p); err != nil {
			return nil, fmt.Errorf("kernel patch #%d (%s): %w", i, p.Comment, err)
		}
	}
	return patches, nil
}

const maxUploadedOCBytes = 256 << 20

// validateOpenCoreBundleTarGz verifies an uploaded OpenCore tarball before it is
// written or accepted as build completion.
func validateOpenCoreBundleTarGz(raw []byte) error {
	if len(raw) == 0 {
		return errors.New("empty OpenCore upload")
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("invalid gzip stream: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var totalBytes int64
	hasKext := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid tar stream: %w", err)
		}
		if hdr.Size < 0 {
			return fmt.Errorf("invalid negative tar entry size: %s", hdr.Name)
		}
		clean := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		if strings.HasPrefix(clean, "/") {
			return fmt.Errorf("absolute tar entry not allowed: %s", hdr.Name)
		}
		for _, seg := range strings.Split(clean, "/") {
			if seg == ".." {
				return fmt.Errorf("unsafe tar entry path: %s", hdr.Name)
			}
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("unsupported tar entry type %d for %s", hdr.Typeflag, hdr.Name)
		}
		totalBytes += hdr.Size
		if totalBytes > maxUploadedOCBytes {
			return errors.New("uploaded OpenCore bundle exceeds maximum size")
		}
		if strings.HasPrefix(clean, "Kexts/") && strings.Contains(clean, ".kext/") {
			hasKext = true
		}
		if clean == "kernel-patches.json" {
			if hdr.Size > 4<<20 {
				return errors.New("kernel-patches.json exceeds size limit")
			}
			patchBytes, rerr := io.ReadAll(io.LimitReader(tr, 4<<20+1))
			if rerr != nil {
				return fmt.Errorf("read kernel-patches.json in upload: %w", rerr)
			}
			if _, perr := parseKernelPatchesJSON(patchBytes); perr != nil {
				return perr
			}
		}
	}
	if !hasKext {
		return errors.New("uploaded OpenCore bundle contains no Kexts/*.kext files")
	}
	return nil
}

func unpackTarGz(tgzPath, dstDir string) error {
	f, err := os.Open(tgzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		rel := filepath.FromSlash(strings.TrimPrefix(hdr.Name, "/"))
		if rel == "." || rel == "" {
			continue
		}
		target := filepath.Join(dstDir, rel)
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dstDir) {
			return fmt.Errorf("unsafe tar entry: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)|0o644)
			if err != nil {
				return err
			}
			_, cErr := io.Copy(out, tr)
			if err := errors.Join(cErr, out.Close()); err != nil {
				return err
			}
		}
	}
	return nil
}

func buildFinalOpenCoreImage(ocZip, vsmcZip, ocBundleDir, fwDir, macAddr, resolution string) (string, error) {
	ocDir := filepath.Join(fwDir, "opencore-1.0.8")
	efiRoot := filepath.Join(ocDir, "root")
	bootDir := filepath.Join(efiRoot, "EFI", "BOOT")
	drvDir := filepath.Join(efiRoot, "EFI", "OC", "Drivers")
	kextsDir := filepath.Join(efiRoot, "EFI", "OC", "Kexts")
	for _, d := range []string{bootDir, drvDir, kextsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", err
		}
	}

	zf, err := zip.OpenReader(ocZip)
	if err != nil {
		return "", err
	}
	defer zf.Close()

	for _, cp := range []struct{ src, dst string }{
		{"X64/EFI/BOOT/BOOTx64.efi", filepath.Join(bootDir, "BOOTx64.efi")},
		{"X64/EFI/OC/OpenCore.efi", filepath.Join(efiRoot, "EFI", "OC", "OpenCore.efi")},
		{"X64/EFI/OC/Drivers/OpenRuntime.efi", filepath.Join(drvDir, "OpenRuntime.efi")},
		{"X64/EFI/OC/Drivers/OpenPartitionDxe.efi", filepath.Join(drvDir, "OpenPartitionDxe.efi")},
		{"X64/EFI/OC/Drivers/OpenHfsPlus.efi", filepath.Join(drvDir, "OpenHfsPlus.efi")},
	} {
		data, err := readZipMember(zf, cp.src)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(cp.dst, data, 0o644); err != nil {
			return "", err
		}
	}
	sampleXML, err := readZipMember(zf, "Docs/Sample.plist", "X64/Docs/Sample.plist")
	if err != nil {
		return "", err
	}

	apfsSrc := filepath.Join(ocBundleDir, "Drivers", "apfs.efi")
	if info, err := os.Stat(apfsSrc); err == nil && info.Mode().IsRegular() {
		if err := copyRegularFile(apfsSrc, filepath.Join(drvDir, "apfs.efi")); err != nil {
			return "", err
		}
	}
	if err := mirrorTree(filepath.Join(ocBundleDir, "Kexts"), kextsDir); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(kextsDir, "VirtualSMC.kext")); errors.Is(err, os.ErrNotExist) {
		if err := extractKextFromZip(vsmcZip, "VirtualSMC", kextsDir); err != nil {
			return "", err
		}
	}

	var patches []ggKernelPatchJSON
	rawPatches, err := os.ReadFile(filepath.Join(ocBundleDir, "kernel-patches.json"))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read kernel-patches.json: %w", err)
		}
	} else {
		patches, err = parseKernelPatchesJSON(rawPatches)
		if err != nil {
			return "", err
		}
	}
	cfgXML, err := buildFinalGoldenGatePlist(sampleXML, kextsDir, drvDir, patches, macAddr, resolution)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(efiRoot, "EFI", "OC", "config.plist"), cfgXML, 0o644); err != nil {
		return "", err
	}

	outImg := filepath.Join(ocDir, "OpenCore.img")
	if err := diskfs.BuildGPTFAT32(efiRoot, outImg, "OPENCORE", 64<<20); err != nil {
		return "", err
	}
	return outImg, nil
}
