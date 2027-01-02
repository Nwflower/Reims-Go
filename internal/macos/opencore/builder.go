package opencore

import (
	"archive/zip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

const (
	// DefaultBootArgs matches upstream reims-util's kernel boot arguments for
	// macOS q35 guests.
	DefaultBootArgs = "keepsyms=1 tlbto_us=0 vti=9 clump_size=16"
	// DefaultPickerVariant is the Acidanthera OpenCanopy icon set under
	// EFI/OC/Resources/Image/.
	DefaultPickerVariant = `Acidanthera\GoldenGate`

	ocBootChimeRelPath = "Audio/OCEFIAudio_VoiceOver_Boot.mp3"
)

// ACPITable describes an additional compiled AML table placed under
// EFI/OC/ACPI/ and enabled in ACPI > Add.
type ACPITable struct {
	Name    string
	Comment string
	Data    []byte
}

// PrebootDriver describes an optional UEFI input driver (e.g. ReimsTablet.efi
// or OpenUsbKbDxe.efi) for FileVault preboot authentication.
type PrebootDriver struct {
	Path      string
	Arguments string
	Comment   string
	LoadEarly bool
	Data      []byte
}

// PrebootInputConfig controls FileVault preboot keyboard/pointer handling in
// UEFI > Input, Misc > Boot > PollAppleHotKeys, and optional preboot drivers.
type PrebootInputConfig struct {
	KeySupport       *bool
	KeySupportMode   string
	PointerSupport   *bool
	PollAppleHotKeys *bool
	Drivers          []PrebootDriver
}

// BuildOptions configures pure-Go assembly of a bootable OpenCore ESP image.
type BuildOptions struct {
	// Extracted OpenCore EFI root (containing either EFI/... or X64/EFI/...).
	OpenCoreDir string
	// Optional OpenCore release zip archive (alternative to OpenCoreDir).
	OpenCoreZip string
	// Optional OcBinaryData Resources directory or zip archive.
	ResourcesDir  string
	BinaryDataZip string
	// Optional Sample.plist path or raw bytes. When omitted, Docs/Sample.plist
	// from OpenCoreDir/OpenCoreZip is used if present, else a clean base plist.
	SamplePlistPath string
	SamplePlist     []byte

	// Core Acidanthera kext bundles. Lilu is always loaded first, VirtualSMC
	// second, followed by ExtraKexts in caller order.
	LiluKextPath       string
	VirtualSMCKextPath string
	ExtraKexts         []KextSpec

	// ACPI tables. SSDT-EC-USBX.aml is always included unless SkipDefaultACPI.
	ACPITables      []ACPITable
	SkipDefaultACPI bool

	// Platform & boot configuration.
	SMBIOS            SMBIOSIdentity
	GuestLang         string
	SIPEnabled        bool
	CSRActiveConfig   []byte
	ShowPicker        bool
	PickerTimeout     int // < 0 defaults to 5s; 0 waits indefinitely
	GraphicalPicker   bool
	BootArgs          string
	DisableCPUIDSpoof bool
	HideVM            bool
	PrebootInput      PrebootInputConfig

	ImageSizeMiB int
	VolumeLabel  string
}

// BuildESP assembles a pure-Go GPT + FAT32 OpenCore ESP image at dstRawPath
// without invoking reims-util, qemu-img, or mtools.
func BuildESP(opts BuildOptions, dstRawPath string) error {
	if strings.TrimSpace(dstRawPath) == "" {
		return fmt.Errorf("destination ESP image path is empty")
	}

	kexts, err := loadOrderedKexts(opts)
	if err != nil {
		return err
	}
	smbios, romBytes, err := resolveBuildSMBIOS(opts.SMBIOS)
	if err != nil {
		return err
	}
	guestLang, err := NormalizeGuestLang(opts.GuestLang)
	if err != nil {
		return err
	}

	files := make(map[string][]byte)
	ocFiles, sampleBytes, driverNames, err := collectOpenCoreTree(opts)
	if err != nil {
		return err
	}
	for k, v := range ocFiles {
		files[k] = v
	}

	if err := collectResources(opts, files); err != nil {
		return err
	}

	acpiEntries, err := collectACPITables(opts, files)
	if err != nil {
		return err
	}

	for _, drv := range opts.PrebootInput.Drivers {
		if err := validatePrebootDriverName(drv.Path); err != nil {
			return err
		}
		if len(drv.Data) == 0 {
			return fmt.Errorf("preboot driver %s has empty payload", drv.Path)
		}
		files["EFI/OC/Drivers/"+drv.Path] = drv.Data
	}

	for _, k := range kexts {
		for rel, data := range k.files {
			files["EFI/OC/Kexts/"+k.bundle+"/"+rel] = data
		}
	}

	// Ensure standard OpenCore folders always exist.
	for _, dir := range []string{"EFI/OC/ACPI/", "EFI/OC/Kexts/", "EFI/OC/Resources/", "EFI/OC/Tools/"} {
		files[dir] = nil
	}

	cfgBytes, err := buildConfigPlist(sampleBytes, opts, smbios, romBytes, guestLang, driverNames, acpiEntries, kexts)
	if err != nil {
		return err
	}
	files["EFI/OC/config.plist"] = cfgBytes

	return writeBuiltESP(dstRawPath, opts.ImageSizeMiB, opts.VolumeLabel, files)
}

func collectACPITables(opts BuildOptions, files map[string][]byte) ([]ACPITable, error) {
	acpiEntries := make([]ACPITable, 0, len(opts.ACPITables)+1)
	if !opts.SkipDefaultACPI {
		acpiEntries = append(acpiEntries, ACPITable{
			Name:    DefaultSSDTECUSBXName,
			Comment: "EC and USBX devices macOS looks for",
			Data:    BuildSSDTECUSBX(),
		})
	}
	for _, tbl := range opts.ACPITables {
		name := filepath.Base(strings.TrimSpace(tbl.Name))
		if name == "" || name == "." || name == ".." || len(tbl.Data) == 0 {
			return nil, fmt.Errorf("invalid ACPI table %q", tbl.Name)
		}
		acpiEntries = append(acpiEntries, ACPITable{
			Name:    name,
			Comment: tbl.Comment,
			Data:    tbl.Data,
		})
	}
	for _, tbl := range acpiEntries {
		files["EFI/OC/ACPI/"+tbl.Name] = tbl.Data
	}
	return acpiEntries, nil
}

func writeBuiltESP(dstRawPath string, sizeMiB int, volumeLabel string, files map[string][]byte) error {
	if sizeMiB <= 0 {
		sizeMiB = diskfs.DefaultESPSizeMiB
	}
	if strings.TrimSpace(volumeLabel) == "" || strings.EqualFold(strings.TrimSpace(volumeLabel), "OPENCORE") {
		return diskfs.BuildESPImage(dstRawPath, sizeMiB, files)
	}
	b := diskfs.NewESPBuilder(sizeMiB)
	b.VolumeLabel = volumeLabel
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.HasSuffix(k, "/") {
			if err := b.AddDir(k); err != nil {
				return err
			}
			continue
		}
		if err := b.AddFile(k, files[k]); err != nil {
			return err
		}
	}
	return b.WriteFile(dstRawPath)
}

func validatePrebootDriverName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.ContainsAny(trimmed, `/\`) {
		return fmt.Errorf("invalid preboot driver path %q", name)
	}
	if !strings.EqualFold(trimmed, "ReimsTablet.efi") && !strings.EqualFold(trimmed, "OpenUsbKbDxe.efi") {
		return fmt.Errorf("unsupported preboot driver %q", name)
	}
	return nil
}

func resolveBuildSMBIOS(in SMBIOSIdentity) (SMBIOSIdentity, []byte, error) {
	id := in
	if strings.TrimSpace(id.Serial) == "" || strings.TrimSpace(id.MLB) == "" || strings.TrimSpace(id.UUID) == "" {
		gen, err := GenerateSMBIOS(id.Model)
		if err != nil {
			return SMBIOSIdentity{}, nil, err
		}
		if strings.TrimSpace(id.Model) == "" {
			id.Model = gen.Model
		}
		if strings.TrimSpace(id.Serial) == "" {
			id.Serial = gen.Serial
		}
		if strings.TrimSpace(id.MLB) == "" {
			id.MLB = gen.MLB
		}
		if strings.TrimSpace(id.UUID) == "" {
			id.UUID = gen.UUID
		}
	}
	if strings.TrimSpace(id.Model) == "" {
		id.Model = "iMac20,1"
	}
	norm, err := NormalizeAndValidateSMBIOS(id)
	if err != nil {
		return SMBIOSIdentity{}, nil, err
	}
	romBytes, err := decodeOrGenerateROM(in.ROM)
	if err != nil {
		return SMBIOSIdentity{}, nil, err
	}
	norm.ROM = fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X",
		romBytes[0], romBytes[1], romBytes[2], romBytes[3], romBytes[4], romBytes[5])
	return norm, romBytes, nil
}

func decodeOrGenerateROM(raw string) ([]byte, error) {
	cleaned := strings.NewReplacer(":", "", "-", "", " ", "").Replace(strings.TrimSpace(raw))
	if cleaned == "" {
		b := make([]byte, 6)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		b[0] = (b[0] & 0xfe) | 0x02 // locally administered unicast MAC
		return b, nil
	}
	if len(cleaned) != 12 {
		return nil, fmt.Errorf("SMBIOS ROM must be 6 bytes (12 hex digits), got %q", raw)
	}
	b, err := hex.DecodeString(cleaned)
	if err != nil {
		return nil, fmt.Errorf("invalid SMBIOS ROM %q: %w", raw, err)
	}
	return b, nil
}

func standardOpenCoreDrivers(graphical bool) []string {
	out := []string{"OpenRuntime.efi", "OpenHfsPlus.efi"}
	if graphical {
		out = append(out, "OpenCanopy.efi")
	}
	return append(out, "AudioDxe.efi", "OpenPartitionDxe.efi", "ResetNvramEntry.efi")
}

func collectOpenCoreTree(opts BuildOptions) (files map[string][]byte, sample []byte, drivers []string, err error) {
	if len(opts.SamplePlist) > 0 {
		sample = append([]byte(nil), opts.SamplePlist...)
	} else if strings.TrimSpace(opts.SamplePlistPath) != "" {
		sample, err = os.ReadFile(opts.SamplePlistPath)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read Sample.plist: %w", err)
		}
	}

	readRel, closer, err := openCoreTreeReader(opts)
	if err != nil {
		return nil, nil, nil, err
	}
	if closer != nil {
		defer closer.Close()
	}

	files = make(map[string][]byte)
	for _, req := range []string{"EFI/BOOT/BOOTx64.efi", "EFI/OC/OpenCore.efi"} {
		data, ok, rerr := readRel(req)
		if rerr != nil {
			return nil, nil, nil, rerr
		}
		if !ok {
			return nil, nil, nil, fmt.Errorf("OpenCore tree missing required file %s", req)
		}
		files[req] = data
	}
	for _, opt := range []string{
		"EFI/BOOT/.contentFlavour",
		"EFI/BOOT/.contentVisibility",
		"EFI/OC/.contentFlavour",
		"EFI/OC/.contentVisibility",
	} {
		data, ok, rerr := readRel(opt)
		if rerr != nil {
			return nil, nil, nil, rerr
		}
		if ok {
			files[opt] = data
		}
	}

	for _, drv := range standardOpenCoreDrivers(opts.GraphicalPicker) {
		rel := "EFI/OC/Drivers/" + drv
		data, ok, rerr := readRel(rel)
		if rerr != nil {
			return nil, nil, nil, rerr
		}
		if !ok {
			if drv == "OpenRuntime.efi" || drv == "OpenHfsPlus.efi" || (opts.GraphicalPicker && drv == "OpenCanopy.efi") {
				return nil, nil, nil, fmt.Errorf("OpenCore tree missing required driver %s", rel)
			}
			continue
		}
		files[rel] = data
		drivers = append(drivers, drv)
	}

	if len(sample) == 0 {
		if data, ok, rerr := readRel("Docs/Sample.plist"); rerr == nil && ok {
			sample = data
		}
	}
	return files, sample, drivers, nil
}

func openCoreTreeReader(opts BuildOptions) (func(string) ([]byte, bool, error), io.Closer, error) {
	if strings.TrimSpace(opts.OpenCoreDir) != "" {
		base := opts.OpenCoreDir
		x64Prefix := ""
		if st, statErr := os.Stat(filepath.Join(base, "X64", "EFI")); statErr == nil && st.IsDir() {
			x64Prefix = "X64"
		}
		return func(rel string) ([]byte, bool, error) {
			candidates := []string{filepath.Join(base, filepath.FromSlash(rel))}
			if x64Prefix != "" && strings.HasPrefix(rel, "EFI/") {
				candidates = append([]string{filepath.Join(base, x64Prefix, filepath.FromSlash(rel))}, candidates...)
			}
			for _, p := range candidates {
				b, rerr := os.ReadFile(p)
				if rerr == nil {
					return b, true, nil
				}
				if !os.IsNotExist(rerr) {
					return nil, false, rerr
				}
			}
			return nil, false, nil
		}, nil, nil
	}
	if strings.TrimSpace(opts.OpenCoreZip) != "" {
		zr, zerr := zip.OpenReader(opts.OpenCoreZip)
		if zerr != nil {
			return nil, nil, fmt.Errorf("open OpenCore zip: %w", zerr)
		}
		index := make(map[string]*zip.File, len(zr.File))
		for _, f := range zr.File {
			index[strings.ToLower(path.Clean(strings.ReplaceAll(f.Name, "\\", "/")))] = f
		}
		return func(rel string) ([]byte, bool, error) {
			candidates := []string{strings.ToLower(rel)}
			if strings.HasPrefix(rel, "EFI/") {
				candidates = append([]string{"x64/" + strings.ToLower(rel)}, candidates...)
			}
			for _, c := range candidates {
				zf, ok := index[c]
				if !ok {
					continue
				}
				b, rerr := readZipBytes(zf)
				if rerr != nil {
					return nil, false, rerr
				}
				return b, true, nil
			}
			return nil, false, nil
		}, zr, nil
	}
	return nil, nil, fmt.Errorf("either OpenCoreDir or OpenCoreZip must be set")
}

func collectResources(opts BuildOptions, files map[string][]byte) error {
	iconsPrefix := "Image/" + strings.ReplaceAll(DefaultPickerVariant, `\`, "/") + "/"
	wantRel := func(rel string) bool {
		if rel == ocBootChimeRelPath {
			return true
		}
		if !opts.GraphicalPicker {
			return false
		}
		return strings.HasPrefix(rel, "Font/") || strings.HasPrefix(rel, "Label/") || strings.HasPrefix(rel, iconsPrefix)
	}

	if strings.TrimSpace(opts.ResourcesDir) != "" {
		return filepath.WalkDir(opts.ResourcesDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			rel, err := filepath.Rel(opts.ResourcesDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if !wantRel(rel) {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			files["EFI/OC/Resources/"+rel] = data
			return nil
		})
	}
	if strings.TrimSpace(opts.BinaryDataZip) == "" {
		return nil
	}
	zr, err := zip.OpenReader(opts.BinaryDataZip)
	if err != nil {
		return fmt.Errorf("open OcBinaryData zip: %w", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		idx := strings.Index(clean, "/Resources/")
		if idx < 0 {
			continue
		}
		rel := clean[idx+len("/Resources/"):]
		if !wantRel(rel) {
			continue
		}
		data, err := readZipBytes(f)
		if err != nil {
			return err
		}
		files["EFI/OC/Resources/"+rel] = data
	}
	return nil
}

func readZipBytes(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}
