package distro

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AndroidMediaFormat identifies the detected binary container or image format
// of a user-supplied official Android media file.
type AndroidMediaFormat string

const (
	AndroidMediaISO          AndroidMediaFormat = "iso"
	AndroidMediaPayloadBin   AndroidMediaFormat = "payload-bin"
	AndroidMediaOTAZip       AndroidMediaFormat = "ota-zip"
	AndroidMediaFastbootTGZ  AndroidMediaFormat = "fastboot-tgz"
	AndroidMediaBootImg      AndroidMediaFormat = "boot-img"
	AndroidMediaSparseImg    AndroidMediaFormat = "sparse-img"
	AndroidMediaRawImg       AndroidMediaFormat = "raw-img"
	AndroidMediaEncryptedOEM AndroidMediaFormat = "encrypted-oem"
	AndroidMediaUnknown      AndroidMediaFormat = "unknown"
)

// AndroidMediaRoute describes the recommended execution path for the inspected media.
type AndroidMediaRoute string

const (
	AndroidRouteX86ISO      AndroidMediaRoute = "x86_64-iso"
	AndroidRouteGSIDirect   AndroidMediaRoute = "gsi-direct"
	AndroidRouteOEMPackage  AndroidMediaRoute = "oem-package"
	AndroidRouteUnsupported AndroidMediaRoute = "unsupported"
)

// AndroidMediaPartitionSummary is a JSON-friendly summary of one partition or
// image component found inside a multi-partition Android package.
type AndroidMediaPartitionSummary struct {
	Name           string `json:"name"`
	SizeBytes      uint64 `json:"size_bytes"`
	SHA256Hex      string `json:"sha256_hex,omitempty"`
	RequiresSource bool   `json:"requires_source,omitempty"`
}

// AndroidMediaReport is the unified inspection result returned for any
// user-selected Android media file (ISO, payload.bin, OTA zip, Fastboot tgz,
// boot.img, sparse image, raw partition image, or encrypted OEM archive).
type AndroidMediaReport struct {
	Path               string                         `json:"path"`
	FileSize           int64                          `json:"file_size"`
	Format             AndroidMediaFormat             `json:"format"`
	RecommendedRoute   AndroidMediaRoute              `json:"recommended_route"`
	Supported          bool                           `json:"supported"`
	NeedsExtraction    bool                           `json:"needs_extraction,omitempty"`
	Summary            string                         `json:"summary"`
	Warnings           []string                       `json:"warnings,omitempty"`
	VolumeID           string                         `json:"volume_id,omitempty"`
	Filesystem         string                         `json:"filesystem,omitempty"`
	SecurityPatchLevel string                         `json:"security_patch_level,omitempty"`
	IsFullPayload      bool                           `json:"is_full_payload,omitempty"`
	Partitions         []AndroidMediaPartitionSummary `json:"partitions,omitempty"`
	BootImage          *AndroidBootImageInfo          `json:"boot_image,omitempty"`
	SparseHeader       *AndroidSparseHeader           `json:"sparse_header,omitempty"`
}

// OfficialAndroidPortal documents a verified official upstream source where
// users can obtain Android OS media directly from its publisher (no mirrors).
type OfficialAndroidPortal struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Category     string `json:"category"`      // "x86_64" | "gsi" | "tools" | "oem-arm64"
	OfficialURL  string `json:"official_url"`  // Always canonical vendor HTTPS URL
	DownloadMode string `json:"download_mode"` // "direct-iso" | "official-web" | "pc-tool-only" | "byo-rom"
	Arch         string `json:"arch"`          // "amd64" | "arm64" | "host-windows"
	Notes        string `json:"notes"`
}

// AndroidMediaInspector inspects arbitrary local Android ROM/image files by
// binary signature, unifying payload.bin, boot.img, Android Sparse, ISO-9660,
// and Fastboot .tgz inspection into one tier-1 entrypoint.
type AndroidMediaInspector struct{}

// Inspect identifies the format, partitions, integrity metadata, and execution
// route for the local file at path without unpacking or modifying it.
func (AndroidMediaInspector) Inspect(path string) (AndroidMediaReport, error) {
	cleaned := strings.TrimSpace(path)
	if cleaned == "" {
		return AndroidMediaReport{}, errors.New("media path is required")
	}
	f, err := os.Open(cleaned)
	if err != nil {
		return AndroidMediaReport{}, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return AndroidMediaReport{}, err
	}
	if st.IsDir() {
		return AndroidMediaReport{}, fmt.Errorf("%q is a directory, expected a media file", cleaned)
	}

	report := AndroidMediaReport{
		Path:             cleaned,
		FileSize:         st.Size(),
		Format:           AndroidMediaUnknown,
		RecommendedRoute: AndroidRouteUnsupported,
	}

	var head [32]byte
	n, err := io.ReadFull(io.NewSectionReader(f, 0, int64(len(head))), head[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return AndroidMediaReport{}, err
	}
	probe := head[:n]

	// 1. Encrypted OEM packages (e.g. legacy OPPO .ozip)
	if len(probe) >= len(oppoEncryptedMagic) && string(probe[:len(oppoEncryptedMagic)]) == oppoEncryptedMagic {
		report.Format = AndroidMediaEncryptedOEM
		report.Summary = "Encrypted OEM package (OPPOENCRYPT! .ozip)"
		report.Warnings = []string{ErrPayloadEncryptedOEM.Error()}
		return report, nil
	}

	// 2. Standalone Android A/B OTA payload.bin ("CrAU")
	if len(probe) >= 4 && string(probe[:4]) == AndroidPayloadMagic {
		return inspectPayloadMedia(cleaned, report, AndroidMediaPayloadBin)
	}

	// 3. ZIP archive: A/B OTA update.zip (payload.bin) or factory/GSI zip
	if len(probe) >= 4 && bytes.Equal(probe[:4], []byte{'P', 'K', 0x03, 0x04}) {
		return inspectZipMedia(cleaned, f, st.Size(), report)
	}

	// 4. Android boot.img v0–v4 ("ANDROID!")
	if len(probe) >= len(AndroidBootMagic) && string(probe[:len(AndroidBootMagic)]) == AndroidBootMagic {
		var bi AndroidBootImageInspector
		info, err := bi.InspectFile(cleaned)
		if err != nil {
			report.Format = AndroidMediaBootImg
			report.Summary = "Invalid or unsupported Android boot.img"
			report.Warnings = []string{err.Error()}
			return report, nil
		}
		report.Format = AndroidMediaBootImg
		report.RecommendedRoute = AndroidRouteGSIDirect
		report.Supported = true
		report.BootImage = &info
		report.Summary = fmt.Sprintf("Android boot.img v%d (kernel %d B, ramdisk %d B, page %d B)",
			info.HeaderVersion, info.KernelSize, info.RamdiskSize, info.PageSize)
		return report, nil
	}

	// 5. Android Sparse Image (0xED26FF3A)
	if len(probe) >= 4 && binary.LittleEndian.Uint32(probe[:4]) == AndroidSparseMagic {
		var sc AndroidSparseConverter
		hdr, err := sc.Inspect(io.NewSectionReader(f, 0, st.Size()))
		if err != nil {
			report.Format = AndroidMediaSparseImg
			report.Summary = "Invalid Android sparse image"
			report.Warnings = []string{err.Error()}
			return report, nil
		}
		report.Format = AndroidMediaSparseImg
		report.RecommendedRoute = AndroidRouteGSIDirect
		report.Supported = true
		report.NeedsExtraction = true
		report.SparseHeader = &hdr
		report.Summary = fmt.Sprintf("Android Sparse Image (virtual %.2f MiB, block %d B, %d chunks; auto-convertible to RAW)",
			float64(hdr.VirtualSize)/(1024*1024), hdr.BlockSize, hdr.TotalChunks)
		return report, nil
	}

	// 6. Gzip-compressed Fastboot .tgz / .tar.gz archive (e.g. Xiaomi HyperOS Fastboot)
	if len(probe) >= 2 && probe[0] == 0x1F && probe[1] == 0x8B {
		if tgzReport, ok := inspectFastbootTGZ(f, st.Size(), report); ok {
			return tgzReport, nil
		}
	}

	// 7. ISO-9660 Primary Volume Descriptor ("CD001" at offset 0x8001)
	if st.Size() >= 0x8048 {
		var pvd [0x48]byte
		if _, err := io.ReadFull(io.NewSectionReader(f, 0x8000, int64(len(pvd))), pvd[:]); err == nil {
			if pvd[0] == 0x01 && string(pvd[1:6]) == "CD001" {
				volID := strings.TrimSpace(string(pvd[40:72]))
				report.Format = AndroidMediaISO
				report.RecommendedRoute = AndroidRouteX86ISO
				report.Supported = true
				report.VolumeID = volID
				report.Summary = fmt.Sprintf("Bootable ISO-9660 image (%s)", volID)
				return report, nil
			}
		}
	}

	// 8. Raw filesystem partition image (ext4 / erofs / raw .img)
	fsKind := detectRawFilesystem(f, st.Size())
	ext := strings.ToLower(filepath.Ext(cleaned))
	if fsKind != "" || ext == ".img" || ext == ".raw" {
		report.Format = AndroidMediaRawImg
		report.RecommendedRoute = AndroidRouteGSIDirect
		report.Supported = true
		if fsKind != "" {
			report.Filesystem = fsKind
			report.Summary = fmt.Sprintf("Raw Android partition image (%s filesystem)", fsKind)
		} else {
			report.Filesystem = "raw"
			report.Summary = "Raw Android disk/partition image"
		}
		return report, nil
	}

	report.Summary = "Unrecognized Android media format"
	report.Warnings = []string{"Supported formats: bootable .iso, A/B OTA payload.bin / .zip, Fastboot .tgz, boot.img, Android Sparse .img, or raw .img/.raw"}
	return report, nil
}

// OfficialPortals returns the curated list of official upstream Android and
// OEM download portals (strictly official publishers, never third-party mirrors).
func (AndroidMediaInspector) OfficialPortals() []OfficialAndroidPortal {
	return []OfficialAndroidPortal{
		{
			ID:           "blissos-x86_64",
			Name:         "Bliss OS (x86_64 FOSS)",
			Category:     "x86_64",
			OfficialURL:  "https://blissos.org/",
			DownloadMode: "direct-iso",
			Arch:         "amd64",
			Notes:        "Open-source PC Android x86_64 ISO; recommended first target on Windows x64 WHP.",
		},
		{
			ID:           "aosp-gsi",
			Name:         "AOSP / Google Generic System Images (GSI)",
			Category:     "gsi",
			OfficialURL:  "https://developer.android.com/topic/generic-system-image/releases",
			DownloadMode: "official-web",
			Arch:         "amd64",
			Notes:        "Official AOSP (Apache-2.0) and GMS test builds; x86_64 builds run natively on WHP.",
		},
		{
			ID:           "android-platform-tools",
			Name:         "Android SDK Platform-Tools (adb)",
			Category:     "tools",
			OfficialURL:  "https://developer.android.com/tools/releases/platform-tools",
			DownloadMode: "direct-iso",
			Arch:         "host-windows",
			Notes:        "Official Google adb.exe for host-to-guest debugging and APK installation.",
		},
		{
			ID:           "flyme-official",
			Name:         "Meizu Flyme / AIOS",
			Category:     "oem-arm64",
			OfficialURL:  "https://www.flyme.cn/firmware.html",
			DownloadMode: "official-web",
			Arch:         "arm64",
			Notes:        "Active official firmware catalog publishing update.zip (payload.bin); ARM64 device build.",
		},
		{
			ID:           "vivo-originos-official",
			Name:         "vivo / iQOO OriginOS",
			Category:     "oem-arm64",
			OfficialURL:  "https://www.vivo.com.cn/upgrade/index.html",
			DownloadMode: "official-web",
			Arch:         "arm64",
			Notes:        "Official upgrade portal for vivo/iQOO recovery zips; ARM64 device build.",
		},
		{
			ID:           "coloros-official",
			Name:         "OPPO / OnePlus / realme (ColorOS)",
			Category:     "oem-arm64",
			OfficialURL:  "https://www.coloros.com/rom",
			DownloadMode: "byo-rom",
			Arch:         "arm64",
			Notes:        "Import official unencrypted payload.bin/.zip locally; legacy encrypted .ozip is not supported.",
		},
		{
			ID:           "xiaomi-hyperos-official",
			Name:         "Xiaomi / REDMI HyperOS",
			Category:     "oem-arm64",
			OfficialURL:  "https://hyperos.mi.com/",
			DownloadMode: "byo-rom",
			Arch:         "arm64",
			Notes:        "Obtain official full recovery .zip or Fastboot .tgz via official device updater/community and import locally.",
		},
		{
			ID:           "honor-magicos-official",
			Name:         "HONOR MagicOS",
			Category:     "oem-arm64",
			OfficialURL:  "https://www.honor.com/cn/tech/honor-suite/",
			DownloadMode: "pc-tool-only",
			Arch:         "arm64",
			Notes:        "No public web ROM catalog; official recovery is gated behind Honor Suite.",
		},
	}
}

func inspectPayloadMedia(path string, report AndroidMediaReport, format AndroidMediaFormat) (AndroidMediaReport, error) {
	var ext AndroidPayloadExtractor
	r, err := ext.Open(path)
	if err != nil {
		report.Format = format
		if errors.Is(err, ErrPayloadCompressedInZip) {
			report.NeedsExtraction = true
			report.Summary = "Android OTA ZIP with compressed payload.bin"
			report.Warnings = []string{err.Error()}
			return report, nil
		}
		report.Summary = "Invalid Android A/B OTA payload"
		report.Warnings = []string{err.Error()}
		return report, nil
	}
	defer r.Close()

	m := r.Manifest()
	report.Format = format
	report.RecommendedRoute = AndroidRouteOEMPackage
	report.IsFullPayload = m.IsFullPayload
	report.SecurityPatchLevel = m.SecurityPatchLevel
	report.NeedsExtraction = true
	report.Supported = m.IsFullPayload
	report.Partitions = make([]AndroidMediaPartitionSummary, 0, len(m.Partitions))
	for _, p := range m.Partitions {
		report.Partitions = append(report.Partitions, AndroidMediaPartitionSummary{
			Name:           p.Name,
			SizeBytes:      p.Size,
			SHA256Hex:      p.SHA256Hex,
			RequiresSource: p.RequiresSource,
		})
	}
	if !m.IsFullPayload {
		report.RecommendedRoute = AndroidRouteUnsupported
		report.Warnings = append(report.Warnings, ErrPayloadIncremental.Error())
		report.Summary = fmt.Sprintf("Incremental Android A/B OTA payload (%d partitions; full OTA required)", len(m.Partitions))
		return report, nil
	}
	report.Summary = fmt.Sprintf("Full Android A/B OTA payload (%d partitions, block %d B)", len(m.Partitions), m.BlockSize)
	return report, nil
}

func inspectZipMedia(path string, f *os.File, size int64, report AndroidMediaReport) (AndroidMediaReport, error) {
	zr, err := zip.NewReader(f, size)
	if err != nil {
		report.Summary = "Corrupt or unreadable ZIP archive"
		report.Warnings = []string{err.Error()}
		return report, nil
	}
	hasPayload := false
	var imgEntries []AndroidMediaPartitionSummary
	for _, zf := range zr.File {
		clean := strings.TrimPrefix(strings.ReplaceAll(zf.Name, "\\", "/"), "./")
		base := filepath.Base(clean)
		if clean == "payload.bin" || strings.HasSuffix(clean, "/payload.bin") {
			hasPayload = true
			break
		}
		if strings.HasSuffix(strings.ToLower(base), ".img") {
			imgEntries = append(imgEntries, AndroidMediaPartitionSummary{
				Name:      strings.TrimSuffix(base, filepath.Ext(base)),
				SizeBytes: zf.UncompressedSize64,
			})
		}
	}
	if hasPayload {
		return inspectPayloadMedia(path, report, AndroidMediaOTAZip)
	}
	if len(imgEntries) > 0 {
		report.Format = AndroidMediaOTAZip
		report.RecommendedRoute = AndroidRouteGSIDirect
		report.Supported = true
		report.NeedsExtraction = true
		report.Partitions = imgEntries
		report.Summary = fmt.Sprintf("Android image archive ZIP (%d .img entries)", len(imgEntries))
		return report, nil
	}
	report.Summary = "ZIP archive does not contain payload.bin or Android .img files"
	report.Warnings = []string{"No payload.bin or .img partition images found in archive"}
	return report, nil
}

func inspectFastbootTGZ(f *os.File, size int64, report AndroidMediaReport) (AndroidMediaReport, bool) {
	gz, err := gzip.NewReader(io.NewSectionReader(f, 0, size))
	if err != nil {
		return report, false
	}
	defer gz.Close()

	const (
		maxScanEntries           = 2048
		maxScanDecompressedBytes = 64 << 20 // 64 MiB decompressed stream budget
		maxScanDuration          = 5 * time.Second
	)
	limited := io.LimitReader(gz, maxScanDecompressedBytes)
	tr := tar.NewReader(limited)
	var imgs []AndroidMediaPartitionSummary
	hasFlashScript := false
	truncated := false
	deadline := time.Now().Add(maxScanDuration)
	for i := 0; i < maxScanEntries; i++ {
		if time.Now().After(deadline) {
			truncated = true
			break
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			truncated = true
			break
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		lower := strings.ToLower(filepath.Base(hdr.Name))
		if strings.HasPrefix(lower, "flash_all") {
			hasFlashScript = true
		}
		if strings.HasSuffix(lower, ".img") {
			imgs = append(imgs, AndroidMediaPartitionSummary{
				Name:      strings.TrimSuffix(lower, ".img"),
				SizeBytes: uint64(max(hdr.Size, 0)),
			})
		}
	}
	if len(imgs) == 0 && !hasFlashScript {
		return report, false
	}
	report.Format = AndroidMediaFastbootTGZ
	report.RecommendedRoute = AndroidRouteOEMPackage
	report.Supported = len(imgs) > 0
	report.NeedsExtraction = true
	report.Partitions = imgs
	if truncated {
		report.Warnings = append(report.Warnings, "Fastboot .tgz scan reached safety budget before end of archive; partition list may be partial")
	}
	report.Summary = fmt.Sprintf("Official Fastboot .tgz package (%d .img partitions)", len(imgs))
	return report, true
}

func detectRawFilesystem(f *os.File, size int64) string {
	// ext2/ext3/ext4 superblock magic 0xEF53 at byte offset 1024 + 56 (1080).
	if size >= 1082 {
		var magic [2]byte
		if _, err := io.ReadFull(io.NewSectionReader(f, 1080, 2), magic[:]); err == nil {
			if binary.LittleEndian.Uint16(magic[:]) == 0xEF53 {
				return "ext4"
			}
		}
	}
	// EROFS superblock magic 0xE0F5E1E2 at byte offset 1024 (common in Android 13+ system/vendor).
	if size >= 1028 {
		var magic [4]byte
		if _, err := io.ReadFull(io.NewSectionReader(f, 1024, 4), magic[:]); err == nil {
			if binary.LittleEndian.Uint32(magic[:]) == 0xE0F5E1E2 {
				return "erofs"
			}
		}
	}
	return ""
}
