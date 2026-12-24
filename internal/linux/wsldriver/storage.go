package wsldriver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const snapshotsDirName = "snapshots"

type snapshotMeta struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CreatedAt    int64  `json:"created_at"`
	Format       string `json:"format,omitempty"` // "tar" (default) or "vhd"
	ArchiveFile  string `json:"archive_file,omitempty"`
	VHDFile      string `json:"vhd_file,omitempty"` // legacy alias
	VMStateBytes int64  `json:"vm_state_bytes"`
}

func (m snapshotMeta) fileName() string {
	if strings.TrimSpace(m.ArchiveFile) != "" {
		return m.ArchiveFile
	}
	return m.VHDFile
}

func snapshotKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:8])
}

// ListSnapshots lists offline VHD restore points stored under <vmDir>/snapshots.
// Unmanaged host WSL distributions return an empty slice.
func (d *Driver) ListSnapshots(ctx context.Context, name string) ([]driver.DiskSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, vmDir, _, err := d.requireManagedTarget(ctx, name)
	if err != nil {
		if errors.Is(err, ErrUnmanagedDistro) {
			return []driver.DiskSnapshot{}, nil
		}
		return nil, err
	}
	snapDir := filepath.Join(vmDir, snapshotsDirName)
	entries, err := os.ReadDir(snapDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []driver.DiskSnapshot{}, nil
		}
		return nil, err
	}
	var out []driver.DiskSnapshot
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(snapDir, entry.Name()))
		if err != nil {
			continue
		}
		var meta snapshotMeta
		if json.Unmarshal(raw, &meta) != nil || meta.Name == "" || meta.fileName() == "" {
			continue
		}
		st, err := os.Stat(filepath.Join(snapDir, meta.fileName()))
		if err != nil || st.IsDir() || st.Size() <= 0 {
			continue
		}
		out = append(out, driver.DiskSnapshot{
			ID:           meta.ID,
			Name:         meta.Name,
			CreatedAt:    meta.CreatedAt,
			VMStateBytes: st.Size(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// RunSnapshot executes an offline WSL restore-point operation ("create",
// "restore", or "delete") strictly on driver-owned stopped distributions.
func (d *Driver) RunSnapshot(ctx context.Context, name, operation, snapName string, stdout, stderr io.Writer) error {
	cleanSnap, err := driver.ValidateSnapshotName(snapName)
	if err != nil {
		return err
	}
	rec, vmDir, _, err := d.requireManagedTarget(ctx, name)
	if err != nil {
		return err
	}
	exactName := rec.Name
	if exactName == "" {
		exactName = strings.TrimSpace(name)
	}
	snapDir := filepath.Join(vmDir, snapshotsDirName)
	key := snapshotKey(cleanSnap)
	archiveFile := key + ".tar"
	archivePath := filepath.Join(snapDir, archiveFile)
	metaPath := filepath.Join(snapDir, key+".json")

	switch operation {
	case "create":
		vm, err := d.Show(ctx, exactName)
		if err != nil {
			return err
		}
		if vm.State != "stopped" {
			return fmt.Errorf("stop WSL distribution %q before creating a snapshot", vm.Name)
		}
		if _, err := os.Stat(metaPath); err == nil {
			return fmt.Errorf("snapshot %q already exists", cleanSnap)
		}
		if err := os.MkdirAll(snapDir, 0o755); err != nil {
			return fmt.Errorf("create snapshots directory: %w", err)
		}
		_ = os.Remove(archivePath)
		outBytes, errBytes, runErr := d.exportTarWithRetry(ctx, vm.Name, archivePath)
		writeDecoded(stdout, outBytes)
		writeDecoded(stderr, errBytes)
		if runErr != nil {
			_ = os.Remove(archivePath)
			return formatWSLError("wsl --export", outBytes, errBytes, runErr)
		}
		st, statErr := os.Stat(archivePath)
		if statErr != nil || st.IsDir() || st.Size() <= 0 {
			_ = os.Remove(archivePath)
			return fmt.Errorf("exported snapshot archive for %q is missing or empty", cleanSnap)
		}
		meta := snapshotMeta{
			ID:           key,
			Name:         cleanSnap,
			CreatedAt:    time.Now().Unix(),
			Format:       "tar",
			ArchiveFile:  archiveFile,
			VMStateBytes: st.Size(),
		}
		if err := atomicfile.WriteJSON(metaPath, meta, 0o644); err != nil {
			_ = os.Remove(archivePath)
			return fmt.Errorf("write snapshot metadata: %w", err)
		}
		return nil

	case "restore":
		vm, err := d.Show(ctx, exactName)
		if err != nil {
			return err
		}
		if vm.State != "stopped" {
			return fmt.Errorf("stop WSL distribution %q before restoring a snapshot", vm.Name)
		}
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			return fmt.Errorf("snapshot %q not found", cleanSnap)
		}
		var meta snapshotMeta
		if err := json.Unmarshal(raw, &meta); err != nil || meta.fileName() == "" {
			return fmt.Errorf("snapshot %q metadata is invalid", cleanSnap)
		}
		restoreFile := filepath.Join(snapDir, meta.fileName())
		st, statErr := os.Stat(restoreFile)
		if statErr != nil || st.IsDir() || st.Size() <= 0 {
			return fmt.Errorf("snapshot %q archive is missing or empty; refusing to unregister %q", cleanSnap, vm.Name)
		}

		d.stopKeepalive(vm.Name)
		uOut, uErr, runErr := d.commander().Run(ctx, "--unregister", vm.Name)
		writeDecoded(stdout, uOut)
		writeDecoded(stderr, uErr)
		if runErr != nil {
			return formatWSLError("wsl --unregister", uOut, uErr, runErr)
		}

		wslVer := rec.WSLVersion
		if wslVer != 1 && wslVer != 2 {
			wslVer = 2
		}
		useVHD := strings.EqualFold(meta.Format, "vhd") || strings.HasSuffix(strings.ToLower(meta.fileName()), ".vhdx")
		iOut, iErr, runErr := d.importArchiveWithRetry(ctx, vm.Name, vmDir, restoreFile, wslVer, useVHD)
		writeDecoded(stdout, iOut)
		writeDecoded(stderr, iErr)
		if runErr != nil {
			// The original distro was already unregistered; attempt one final
			// background re-import before surfacing manual recovery instructions.
			if rOut, rErr, retryErr := d.importArchiveWithRetry(context.Background(), vm.Name, vmDir, restoreFile, wslVer, useVHD); retryErr == nil {
				writeDecoded(stdout, rOut)
				writeDecoded(stderr, rErr)
			} else {
				writeDecoded(stderr, rErr)
				return fmt.Errorf("%w (distribution %q was already unregistered; snapshot archive remains at %q and can be restored manually with: wsl --import %s %s %s)",
					formatWSLError("wsl --import", iOut, iErr, runErr), vm.Name, restoreFile, vm.Name, vmDir, restoreFile)
			}
		}
		d.refreshRecordLxss(ctx, vm.Name, vmDir, &rec)
		return driver.WriteVMRecord(vmDir, recordFilename, rec)

	case "delete":
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			return fmt.Errorf("snapshot %q not found", cleanSnap)
		}
		var meta snapshotMeta
		if json.Unmarshal(raw, &meta) == nil && meta.fileName() != "" {
			_ = os.Remove(filepath.Join(snapDir, meta.fileName()))
		}
		_ = os.Remove(archivePath)
		if err := os.Remove(metaPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove snapshot metadata: %w", err)
		}
		return nil

	default:
		return fmt.Errorf("unknown snapshot operation %q", operation)
	}
}

// CloneCoW exports a stopped managed WSL distribution to a temporary VHD and
// imports it under cloneName inside <dataRoot>/vms/wsl/<cloneName>.
func (d *Driver) CloneCoW(ctx context.Context, sourceName, cloneName string, stdout, stderr io.Writer) error {
	_, err := d.CloneCoWWithInfo(ctx, sourceName, cloneName, stdout, stderr)
	return err
}

// CloneCoWWithInfo clones a stopped managed WSL distribution and returns its VMInfo.
func (d *Driver) CloneCoWWithInfo(ctx context.Context, sourceName, cloneName string, stdout, stderr io.Writer) (driver.VMInfo, error) {
	srcRec, _, _, err := d.requireManagedTarget(ctx, sourceName)
	if err != nil {
		return driver.VMInfo{}, err
	}
	srcExact := srcRec.Name
	if srcExact == "" {
		srcExact = strings.TrimSpace(sourceName)
	}
	srcVM, err := d.Show(ctx, srcExact)
	if err != nil {
		return driver.VMInfo{}, err
	}
	if srcVM.State != "stopped" {
		return driver.VMInfo{}, fmt.Errorf("stop WSL distribution %q before cloning", srcVM.Name)
	}

	target := strings.TrimSpace(cloneName)
	if target == "" || !reDistroName.MatchString(target) || isHardDeniedDistroName(target) {
		return driver.VMInfo{}, fmt.Errorf("invalid clone distribution name %q", cloneName)
	}
	existing, err := d.List(ctx)
	if err != nil {
		return driver.VMInfo{}, err
	}
	for _, vm := range existing {
		if strings.EqualFold(vm.Name, target) {
			return driver.VMInfo{}, fmt.Errorf("WSL distribution %q already exists", target)
		}
	}

	vmsRoot := d.vmsRoot()
	if vmsRoot == "" {
		return driver.VMInfo{}, errors.New("data root is not configured")
	}
	cloneDir := filepath.Join(vmsRoot, target)
	if err := os.MkdirAll(cloneDir, 0o755); err != nil {
		return driver.VMInfo{}, fmt.Errorf("create clone directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(cloneDir) }

	tmpTar := filepath.Join(cloneDir, ".clone-export.tar")
	eOut, eErr, runErr := d.exportTarWithRetry(ctx, srcVM.Name, tmpTar)
	writeDecoded(stdout, eOut)
	writeDecoded(stderr, eErr)
	if runErr != nil {
		cleanup()
		return driver.VMInfo{}, formatWSLError("wsl --export", eOut, eErr, runErr)
	}
	defer os.Remove(tmpTar)

	rollbackClone := func() {
		_, _, _ = d.commander().Run(context.Background(), "--unregister", target)
		cleanup()
	}

	wslVer := srcRec.WSLVersion
	if wslVer != 1 && wslVer != 2 {
		wslVer = 2
	}
	iOut, iErr, runErr := d.importArchiveWithRetry(ctx, target, cloneDir, tmpTar, wslVer, false)
	writeDecoded(stdout, iOut)
	writeDecoded(stderr, iErr)
	if runErr != nil {
		rollbackClone()
		return driver.VMInfo{}, formatWSLError("wsl --import", iOut, iErr, runErr)
	}

	if err := driver.WriteOwnerDriver(cloneDir, d.ID()); err != nil {
		rollbackClone()
		return driver.VMInfo{}, fmt.Errorf("write clone owner marker: %w", err)
	}
	cloneRec := vmRecord{
		Name:        target,
		DriverID:    d.ID(),
		BasePath:    normalizeLxssPath(cloneDir),
		Distro:      srcRec.Distro,
		Version:     srcRec.Version,
		Arch:        srcRec.Arch,
		InstallDir:  cloneDir,
		WSLVersion:  wslVer,
		DefaultUser: srcRec.DefaultUser,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	d.refreshRecordLxss(ctx, target, cloneDir, &cloneRec)
	if err := driver.WriteVMRecord(cloneDir, recordFilename, cloneRec); err != nil {
		rollbackClone()
		return driver.VMInfo{}, fmt.Errorf("write clone metadata record: %w", err)
	}
	return d.Show(ctx, target)
}

func (d *Driver) refreshRecordLxss(ctx context.Context, name, installDir string, rec *vmRecord) {
	rec.BasePath = normalizeLxssPath(installDir)
	if lxssMap, err := d.lxssInspector().Inspect(ctx); err == nil {
		if lx, ok := lxssMap[strings.ToLower(name)]; ok {
			rec.LxssGUID = lx.GUID
			if lx.BasePath != "" {
				rec.BasePath = lx.BasePath
			}
		}
	}
}

// exportTarWithRetry exports a WSL distribution to a portable .tar archive.
// Unlike --format vhd, tar export works cleanly without hitting VHDX sharing
// locks while the shared WSL2 utility VM is still running for other distros.
func (d *Driver) exportTarWithRetry(ctx context.Context, distroName, outPath string) ([]byte, []byte, error) {
	return d.runWSLSharingRetry(ctx, func() ([]byte, []byte, error) {
		_ = os.Remove(outPath)
		return d.commander().Run(ctx, "--export", distroName, outPath)
	})
}

func (d *Driver) importArchiveWithRetry(ctx context.Context, distroName, installDir, archivePath string, wslVer int, useVHD bool) ([]byte, []byte, error) {
	return d.runWSLSharingRetry(ctx, func() ([]byte, []byte, error) {
		args := []string{"--import", distroName, installDir, archivePath}
		if useVHD {
			args = append(args, "--vhd")
		}
		args = append(args, "--version", strconv.Itoa(wslVer))
		return d.commander().Run(ctx, args...)
	})
}

// runWSLSharingRetry absorbs the brief asynchronous VHDX detach window right
// after `wsl --terminate` where WSL reports ERROR_SHARING_VIOLATION.
func (d *Driver) runWSLSharingRetry(ctx context.Context, fn func() ([]byte, []byte, error)) ([]byte, []byte, error) {
	const maxAttempts = 6
	var outBytes, errBytes []byte
	var err error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		outBytes, errBytes, err = fn()
		if err == nil || !isWSLSharingViolation(outBytes, errBytes, err) || attempt == maxAttempts-1 {
			return outBytes, errBytes, err
		}
		wait := time.Duration(attempt+1) * 400 * time.Millisecond
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return outBytes, errBytes, ctx.Err()
		case <-timer.C:
		}
	}
	return outBytes, errBytes, err
}

func isWSLSharingViolation(outBytes, errBytes []byte, err error) bool {
	combined := strings.ToLower(decodeWSLOutput(outBytes) + "\n" + decodeWSLOutput(errBytes))
	if err != nil {
		combined += "\n" + strings.ToLower(err.Error())
	}
	return strings.Contains(combined, "error_sharing_violation") ||
		strings.Contains(combined, "being used by another process") ||
		strings.Contains(combined, "另一个程序正在使用此文件")
}
