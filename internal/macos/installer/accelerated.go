package installer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

func resolveOfflineRelease(releases []Release, version string) (Release, bool) {
	if len(releases) == 0 {
		return Release{}, false
	}
	v := strings.TrimSpace(version)
	low := strings.ToLower(v)
	if low == "" || low == "latest" {
		return releases[0], true
	}
	for _, r := range releases {
		if strings.EqualFold(r.Version, v) || strings.EqualFold(r.Build, v) || strings.EqualFold(r.Product, v) {
			return r, true
		}
	}
	// Major version (e.g. "26" -> newest 26.x) or codename (e.g. "tahoe", "sequoia").
	for _, r := range releases {
		if strings.HasPrefix(strings.ToLower(r.Version), low+".") {
			return r, true
		}
		name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(r.Title)), "macos ")
		if name == low || strings.ReplaceAll(name, " ", "-") == low {
			return r, true
		}
	}
	return Release{}, false
}

func offlineImageFilename(r Release) string {
	title := strings.TrimSpace(r.Title)
	title = strings.TrimPrefix(title, "macOS ")
	title = strings.TrimPrefix(title, "MacOS ")
	title = strings.ReplaceAll(strings.TrimSpace(title), " ", "-")
	if title == "" {
		title = "Release"
	}
	return fmt.Sprintf("macOS-%s-%s-%s-offline-installer.img", title, r.Version, r.Build)
}

func findOfflinePkgRegion(partPath string) (offset, size int64, ok bool) {
	f, err := os.Open(partPath)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	off, sz, err := FindFileInHFSPlusImage(f, "InstallAssistant.pkg")
	if err != nil || off <= 0 || sz <= 0 {
		return 0, 0, false
	}
	return off, sz, true
}

// downloadOffline reserves both payloads in one GPT image. Re-open the
// filesystem metadata before handing offsets to the downloader, including on
// resume from an older client. Never publish a provider's unchecked bytes.
func (c *Client) downloadOffline(ctx context.Context, version string, update func(Update)) (*Result, error) {
	releases, err := c.ListOffline(ctx, update)
	if err != nil {
		return nil, err
	}
	rel, ok := resolveOfflineRelease(releases, version)
	if !ok {
		return nil, fmt.Errorf("no offline installer for %q", version)
	}
	board, ok := resolveOnlineRelease(builtinOnlineReleases, rel.Title)
	if !ok {
		return nil, fmt.Errorf("no recovery board for %s", rel.Title)
	}
	client := c.metadataClient()
	defer client.CloseIdleConnections()
	integrity, err := appleMetadata(ctx, client, rel.IntegrityURL, 32<<20)
	if err != nil {
		return nil, err
	}
	manifest, err := downloader.ParseCNKL(integrity)
	if err != nil {
		return nil, err
	}
	if manifest.TotalSize != rel.Size {
		return nil, errors.New("installer package size differs from catalog")
	}
	final := filepath.Join(c.InstallersDir, offlineImageFilename(rel))
	result := &Result{Image: final, Version: rel.Version, Build: rel.Build}
	if st, err := os.Lstat(final); err == nil {
		if !st.Mode().IsRegular() || !verifyRecoveryPartition(ctx, final) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, errors.New("existing offline image has invalid recovery media")
		}
		if err := verifyPackage(ctx, final, manifest); err != nil {
			return nil, err
		}
		return result, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	part := final + ".part"
	st, err := os.Lstat(part)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var rec *recoveryPartitionInfo
	if st != nil {
		if !st.Mode().IsRegular() {
			return nil, errors.New("invalid offline partial file")
		}
		rec, ok = inspectRecoveryPartition(ctx, part, true)
		if !ok || !rec.contiguous {
			return nil, errors.New("cannot resume incompatible recovery partition, remove the partial image first")
		}
	}
	if rec == nil || !rec.verified {
		var expected []byte
		if rec != nil {
			expected = rec.chunklist
		}
		req, cl, err := c.recoveryRequest(ctx, board, expected, update)
		if err != nil {
			return nil, err
		}
		if cl.TotalSize < 1<<20 || cl.TotalSize > math.MaxUint32 {
			return nil, errors.New("invalid FAT32 recovery image size")
		}
		if rec == nil {
			volume := &recoveryVolume{uint32(cl.TotalSize), req.IntegrityBytes}
			if err := buildDiskImage(part, "Installer", []HFSFile{{Name: "InstallAssistant.pkg", Size: rel.Size, reserve: true}}, volume); err != nil {
				return nil, err
			}
			rec, ok = inspectRecoveryPartition(ctx, part, false)
			if !ok || !rec.contiguous || !bytes.Equal(rec.chunklist, req.IntegrityBytes) {
				return nil, errors.New("invalid new recovery partition")
			}
		}
		req.DestPath, req.DestOffset = part, rec.dmgOffset
		if err := c.transfer(ctx, req, "downloading "+board.Name+" recovery", update); err != nil {
			return nil, err
		}
	}
	off, size, ok := findOfflinePkgRegion(part)
	if !ok || size != rel.Size || off > rec.dmgOffset-size {
		return nil, errors.New("invalid InstallAssistant.pkg extent")
	}
	req := downloader.Request{URL: rel.URL, IntegrityBytes: integrity, DestPath: part, DestOffset: off, ExpectedSize: size, Resume: true, DirectHint: true}
	if err := c.transfer(ctx, req, "downloading "+rel.Title+" "+rel.Version, update); err != nil {
		return nil, err
	}
	update(Update{Kind: KindStep, Message: "verifying offline installer", Percent: -1})
	if !verifyRecoveryPartition(ctx, part) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("offline recovery validation failed")
	}
	if err := verifyPackage(ctx, part, manifest); err != nil {
		return nil, err
	}
	if err := os.Rename(part, final); err != nil {
		return nil, err
	}
	return result, nil
}

func verifyPackage(ctx context.Context, path string, manifest *downloader.Chunklist) error {
	off, size, ok := findOfflinePkgRegion(path)
	if !ok || size != manifest.TotalSize {
		return errors.New("invalid installer package extent")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return verifyChunks(ctx, io.NewSectionReader(f, off, size), manifest)
}

type recoveryPartitionInfo struct {
	dmgOffset  int64
	dmgSize    int64
	contiguous bool
	chunklist  []byte
	verified   bool
}

// verifyRecoveryPartition checks GPT partition 2 (FAT32 RECOVERY) inside a
// reims-util .img.part file and verifies that BaseSystem.dmg exists and matches
// every SHA-256 chunk in BaseSystem.chunklist (CNKL).
func verifyRecoveryPartition(ctx context.Context, imagePath string) bool {
	info, ok := inspectRecoveryPartition(ctx, imagePath, true)
	return ok && info.verified
}

// inspectRecoveryPartition locates BaseSystem.dmg and BaseSystem.chunklist inside
// GPT partition 2 (FAT32 RECOVERY). When verifyData is true, it also streams
// BaseSystem.dmg and verifies every CNKL SHA-256 chunk.
func inspectRecoveryPartition(ctx context.Context, imagePath string, verifyData bool) (*recoveryPartitionInfo, bool) {
	f, err := os.Open(imagePath)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	reader := diskfs.NewFileReader(f)
	parts, err := diskfs.ReadGPTPartitions(reader)
	if err != nil || len(parts) < 2 {
		return nil, false
	}
	// Partition 2 (index 1) is the FAT32 Recovery partition.
	part := parts[1]
	partOff, partSize, err := part.ByteRange()
	if err != nil {
		return nil, false
	}
	partReader, err := diskfs.PartitionReader(reader, part)
	if err != nil {
		return nil, false
	}
	fs, err := diskfs.OpenFAT32(partReader, 0)
	if err != nil || fs.BytesPerSector != 512 {
		return nil, false
	}

	rootEntries, err := fs.ReadDir(fs.RootCluster)
	if err != nil {
		return nil, false
	}
	var bootDirClus uint32
	for _, e := range rootEntries {
		upper := strings.ToUpper(e.ShortName)
		if (e.Attr&0x10) != 0 && (strings.HasPrefix(upper, "COM") || strings.Contains(upper, "BOO")) {
			bootDirClus = e.FirstCluster
			break
		}
	}
	if bootDirClus < 2 {
		return nil, false
	}
	subEntries, err := fs.ReadDir(bootDirClus)
	if err != nil {
		return nil, false
	}
	var dmgEnt, chuEnt diskfs.DirEntry
	for _, e := range subEntries {
		if (e.Attr & 0x10) != 0 {
			continue
		}
		upper := strings.ToUpper(e.ShortName)
		if strings.HasSuffix(upper, ".DMG") {
			dmgEnt = e
		} else if strings.HasSuffix(upper, ".CHU") {
			chuEnt = e
		}
	}
	if dmgEnt.FirstCluster < 2 || dmgEnt.Size < 1<<20 || chuEnt.FirstCluster < 2 || chuEnt.Size < 36 || chuEnt.Size > 16<<20 {
		return nil, false
	}

	chuBytes, err := fs.ReadChain(chuEnt.FirstCluster, int64(chuEnt.Size))
	if err != nil {
		return nil, false
	}
	cl, err := parseSignedRecoveryChunklist(chuBytes)
	if err != nil || cl.TotalSize != int64(dmgEnt.Size) {
		return nil, false
	}

	dmgRelOff := fs.ClusterOffset(dmgEnt.FirstCluster)
	dmgSize := uint64(dmgEnt.Size)
	if dmgRelOff > partSize || dmgSize > partSize-dmgRelOff {
		return nil, false
	}
	if partOff > math.MaxInt64 || dmgRelOff > uint64(math.MaxInt64)-partOff {
		return nil, false
	}
	info := &recoveryPartitionInfo{
		dmgOffset:  int64(partOff + dmgRelOff),
		dmgSize:    int64(dmgEnt.Size),
		contiguous: fs.IsContiguous(dmgEnt.FirstCluster, int64(dmgEnt.Size)),
		chunklist:  chuBytes,
	}
	if !verifyData {
		return info, true
	}

	if info.contiguous {
		info.verified = verifyChunks(ctx, io.NewSectionReader(f, info.dmgOffset, info.dmgSize), cl) == nil
		return info, true
	}
	// Stream BaseSystem.dmg clusters sequentially and verify every CNKL chunk SHA-256.
	c := dmgEnt.FirstCluster
	clusSize := int64(fs.ClusterSize)
	var remInClus int64
	clusBuf := make([]byte, clusSize)
	var clusPos int64
	readDmg := func(p []byte) error {
		off := 0
		for off < len(p) {
			if remInClus == 0 {
				if c < 2 || c >= diskfs.FATEOC {
					return io.ErrUnexpectedEOF
				}
				if err := fs.ReadCluster(c, clusBuf); err != nil {
					return err
				}
				next, err := fs.ReadFAT(c)
				if err != nil {
					return err
				}
				c = next
				clusPos = 0
				remInClus = clusSize
			}
			n := copy(p[off:], clusBuf[clusPos:clusPos+remInClus])
			off += n
			clusPos += int64(n)
			remInClus -= int64(n)
		}
		return nil
	}

	var chunkBuf []byte
	for _, ch := range cl.Chunks {
		if ctx.Err() != nil {
			return info, true
		}
		if int64(cap(chunkBuf)) < ch.Size {
			chunkBuf = make([]byte, ch.Size)
		} else {
			chunkBuf = chunkBuf[:ch.Size]
		}
		if err := readDmg(chunkBuf); err != nil {
			return info, true
		}
		if sha256.Sum256(chunkBuf) != ch.SHA256 {
			return info, true
		}
	}
	info.verified = true
	return info, true
}
