package app

import (
	"bufio"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/ulikunitz/xz"
)

// iosFirmwareTOC mirrors the subset of the XAR table-of-contents we need to
// locate and extract iOS firmware files (kernel + ramdisk) from an IPSW.
// The root element of a XAR TOC is <toc>, so the unmarshaled struct maps its
// <file> children directly.
type iosFirmwareTOC struct {
	Files []iosFirmwareXARFile `xml:"file"`
}

type iosFirmwareXARFile struct {
	Name  string               `xml:"name"`
	Type  string               `xml:"type"`
	Data  *iosFirmwareXARData  `xml:"data"`
	Files []iosFirmwareXARFile `xml:"file"`
}

type iosFirmwareXARData struct {
	Offset int64 `xml:"offset"`
	Length int64 `xml:"length"`
	Size   int64 `xml:"size"`
}

// linuxIOSExtractFirmware locates the kernel and ramdisk inside an Apple-signed
// iOS IPSW (a XAR archive) and extracts them into the VM directory so QEMU's
// aarch64 virt machine can boot them via -kernel / -initrd.
//
// iOS firmware is signed by Apple; we cannot re-sign it. Instead we extract the
// Apple-signed kernel and ramdisk verbatim from the official IPSW, which is the
// only legally and technically viable way to run iOS under QEMU.
//
// It returns the absolute paths of the extracted kernel and ramdisk. If a
// needed file is absent from the archive, an error is returned describing what
// was found instead, so the user can diagnose the IPSW.
func linuxIOSExtractFirmware(vmDir string, cfg config.Config, conf linuxVMConfig) (kernelPath, initrdPath string, err error) {
	if err := os.MkdirAll(filepath.Join(vmDir, "firmware"), 0o755); err != nil {
		return "", "", err
	}

	// Resolve the IPSW: prefer the configured ISO path, else the built-in image
	// cache for the requested image id.
	ipswPath := strings.TrimSpace(conf.ISO)
	if ipswPath == "" && conf.Image != linuxLocalImageID {
		if image, ok := linuxImageByID(conf.Image); ok && image.Family == "ios" {
			ipswPath = linuxISOPath(cfg, image)
		}
	}
	if ipswPath == "" {
		return "", "", errors.New("未找到 iOS IPSW 固件镜像")
	}
	if st, serr := os.Stat(ipswPath); serr != nil || st.IsDir() || st.Size() == 0 {
		return "", "", fmt.Errorf("找不到 iOS IPSW 固件镜像: %s", ipswPath)
	}

	f, err := os.Open(ipswPath)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	toc, heapBase, err := readIOSXARToC(f)
	if err != nil {
		return "", "", err
	}

	// Locate kernel and ramdisk by name. iOS IPSW stores the kernel as
	// "kernelcache" (or "kernel") and the ramdisk as "ramdisk".
	var kernelEntry, ramdiskEntry *iosFirmwareXARFile
	var found []string
	var walk func(list []iosFirmwareXARFile)
	walk = func(list []iosFirmwareXARFile) {
		for i := range list {
			e := &list[i]
			found = append(found, e.Name)
			name := strings.ToLower(e.Name)
			if e.Data != nil && e.Data.Length > 0 {
				if kernelEntry == nil && (name == "kernelcache" || name == "kernel") {
					kernelEntry = e
				}
				if ramdiskEntry == nil && (name == "ramdisk" || name == "ramdisk.dmg") {
					ramdiskEntry = e
				}
			}
			if len(e.Files) > 0 {
				walk(e.Files)
			}
		}
	}
	walk(toc.Files)

	if kernelEntry == nil {
		return "", "", fmt.Errorf("iOS IPSW 中未找到内核（kernelcache/kernel），已发现: %s", strings.Join(uniqueNames(found), ", "))
	}
	if ramdiskEntry == nil {
		return "", "", fmt.Errorf("iOS IPSW 中未找到 ramdisk，已发现: %s", strings.Join(uniqueNames(found), ", "))
	}

	kernelPath = filepath.Join(vmDir, "firmware", "kernel")
	initrdPath = filepath.Join(vmDir, "firmware", "ramdisk")
	if err := extractIOSXARFile(f, heapBase, kernelEntry, kernelPath); err != nil {
		return "", "", fmt.Errorf("提取内核失败: %w", err)
	}
	if err := extractIOSXARFile(f, heapBase, ramdiskEntry, initrdPath); err != nil {
		return "", "", fmt.Errorf("提取 ramdisk 失败: %w", err)
	}
	return kernelPath, initrdPath, nil
}

// readIOSXARToC parses the XAR table of contents from the start of the archive
// and returns it along with the absolute file offset where the data heap begins.
func readIOSXARToC(r io.ReaderAt) (*iosFirmwareTOC, int64, error) {
	var hdr [28]byte
	if _, err := r.ReadAt(hdr[:], 0); err != nil {
		return nil, 0, fmt.Errorf("读取 XAR 头失败: %w", err)
	}
	if string(hdr[0:4]) != "xar!" {
		return nil, 0, errors.New("不是 XAR 归档（IPSW 格式不匹配）")
	}
	hdrSize := int64(binary.BigEndian.Uint16(hdr[4:6]))
	tocCompLen := int64(binary.BigEndian.Uint64(hdr[8:16]))
	if hdrSize < 28 || tocCompLen <= 0 || tocCompLen > 256<<20 {
		return nil, 0, fmt.Errorf("无效的 XAR TOC 长度 %d", tocCompLen)
	}

	zr, err := zlib.NewReader(io.NewSectionReader(r, hdrSize, tocCompLen))
	if err != nil {
		return nil, 0, fmt.Errorf("解压 XAR TOC 失败: %w", err)
	}
	defer zr.Close()
	tocBytes, err := io.ReadAll(io.LimitReader(zr, 256<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("读取 XAR TOC 失败: %w", err)
	}

	var toc iosFirmwareTOC
	if err := xml.Unmarshal(tocBytes, &toc); err != nil {
		return nil, 0, fmt.Errorf("解析 XAR TOC XML 失败: %w", err)
	}
	heapBase := hdrSize + tocCompLen
	return &toc, heapBase, nil
}

// extractIOSXARFile writes one file's data from the XAR heap to destPath.
func extractIOSXARFile(r io.ReaderAt, heapBase int64, e *iosFirmwareXARFile, destPath string) error {
	if e.Data == nil || e.Data.Length <= 0 {
		return errors.New("条目无数据")
	}
	start := heapBase + e.Data.Offset
	sec := io.NewSectionReader(r, start, e.Data.Length)
	br := bufio.NewReaderSize(sec, 1<<20)

	// The IPSW heap entries may be compressed. Detect and transparently
	// decompress gzip / xz payloads; otherwise copy raw.
	magic, err := br.Peek(6)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var src io.Reader = br
	var closeFn func()
	switch {
	case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		gr, gerr := gzip.NewReader(br)
		if gerr != nil {
			return fmt.Errorf("打开 gzip 固件失败: %w", gerr)
		}
		src = gr
		closeFn = func() { _ = gr.Close() }
	case len(magic) >= 6 && string(magic[:6]) == string([]byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		xr, xerr := xz.NewReader(br)
		if xerr != nil {
			return fmt.Errorf("打开 xz 固件失败: %w", xerr)
		}
		src = xr
		// xz.Reader is a stateless stream decoder with no resources to release.
	}

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()
	if closeFn != nil {
		defer closeFn()
	}
	if _, err := io.Copy(out, src); err != nil {
		return err
	}
	return nil
}

func uniqueNames(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range list {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}
