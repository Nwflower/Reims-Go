package vmmdriver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/distro"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const snapshotsDirName = "snapshots"

type vmmSnapshotMeta struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	CreatedAt    int64    `json:"created_at"`
	DiskFile     string   `json:"disk_file,omitempty"`
	VMStateBytes int64    `json:"vm_state_bytes"`
	Config       VMConfig `json:"config"`
}

func snapshotKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:8])
}

// ListSnapshots returns offline restore points stored under <vmDir>/snapshots.
func (d *Driver) ListSnapshots(ctx context.Context, name string) ([]driver.DiskSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return nil, err
	}
	snapRoot := filepath.Join(vmDir, snapshotsDirName)
	entries, err := os.ReadDir(snapRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return []driver.DiskSnapshot{}, nil
		}
		return nil, err
	}
	var out []driver.DiskSnapshot
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(snapRoot, entry.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "snapshot.json"))
		if err != nil {
			continue
		}
		var meta vmmSnapshotMeta
		if json.Unmarshal(raw, &meta) != nil || meta.Name == "" {
			continue
		}
		size := meta.VMStateBytes
		if meta.DiskFile != "" {
			st, err := os.Stat(filepath.Join(dir, meta.DiskFile))
			if err != nil || st.IsDir() {
				continue
			}
			size = st.Size()
		}
		out = append(out, driver.DiskSnapshot{
			ID:           meta.ID,
			Name:         meta.Name,
			CreatedAt:    meta.CreatedAt,
			VMStateBytes: size,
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

// RunSnapshot performs offline snapshot create/restore/delete for a stopped
// reims-vmm VM using sparse RAW disk copies.
func (d *Driver) RunSnapshot(ctx context.Context, name, operation, snapName string, _, _ io.Writer) error {
	cleanSnap, err := driver.ValidateSnapshotName(snapName)
	if err != nil {
		return err
	}
	unlock := d.lockVM(name)
	defer unlock()

	cfg, vmDir, err := d.findOwnedVM(name)
	if err != nil {
		return err
	}
	if sess := d.getSession(cfg.Name); sess != nil && sess.client != nil && !sess.client.isDone() {
		return fmt.Errorf("stop Linux VM %q before %s snapshot", cfg.Name, operation)
	}

	key := snapshotKey(cleanSnap)
	snapDir := filepath.Join(vmDir, snapshotsDirName, key)
	metaPath := filepath.Join(snapDir, "snapshot.json")

	switch operation {
	case "create":
		if _, err := os.Stat(metaPath); err == nil {
			return fmt.Errorf("snapshot %q already exists", cleanSnap)
		}
		if err := os.MkdirAll(snapDir, 0o755); err != nil {
			return fmt.Errorf("create snapshot directory: %w", err)
		}
		meta := vmmSnapshotMeta{
			ID:        key,
			Name:      cleanSnap,
			CreatedAt: time.Now().Unix(),
			Config:    cfg,
		}
		if len(cfg.Disks) > 0 && !cfg.Disks[0].ReadOnly && strings.TrimSpace(cfg.Disks[0].Path) != "" {
			diskDst := filepath.Join(snapDir, "disk.raw")
			if err := distro.CopySparseFile(ctx, cfg.Disks[0].Path, diskDst); err != nil {
				_ = os.RemoveAll(snapDir)
				return fmt.Errorf("copy VM disk into snapshot: %w", err)
			}
			if st, err := os.Stat(diskDst); err == nil {
				meta.VMStateBytes = st.Size()
			}
			meta.DiskFile = "disk.raw"
		}
		if err := atomicfile.WriteJSON(metaPath, meta, 0o644); err != nil {
			_ = os.RemoveAll(snapDir)
			return fmt.Errorf("write snapshot metadata: %w", err)
		}
		return nil

	case "restore":
		raw, err := os.ReadFile(metaPath)
		if err != nil {
			return fmt.Errorf("snapshot %q not found", cleanSnap)
		}
		var meta vmmSnapshotMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			return fmt.Errorf("invalid snapshot metadata for %q: %w", cleanSnap, err)
		}
		if meta.DiskFile != "" {
			snapDisk := filepath.Join(snapDir, meta.DiskFile)
			if _, err := os.Stat(snapDisk); err != nil {
				return fmt.Errorf("snapshot %q disk image is missing: %w", cleanSnap, err)
			}
			targetDisk := ""
			if len(cfg.Disks) > 0 && !cfg.Disks[0].ReadOnly && strings.TrimSpace(cfg.Disks[0].Path) != "" {
				targetDisk = cfg.Disks[0].Path
			} else if len(meta.Config.Disks) > 0 {
				targetDisk = meta.Config.Disks[0].Path
			}
			if targetDisk == "" {
				targetDisk = filepath.Join(vmDir, "disk.raw")
			}
			if err := distro.CopySparseFile(ctx, snapDisk, targetDisk); err != nil {
				return fmt.Errorf("restore VM disk from snapshot: %w", err)
			}
			if len(meta.Config.Disks) > 0 {
				meta.Config.Disks[0].Path = targetDisk
			}
		}
		restored := meta.Config
		restored.Name = cfg.Name
		return driver.WriteVMRecord(vmDir, configFilename, restored)

	case "delete":
		if _, err := os.Stat(metaPath); err != nil {
			return fmt.Errorf("snapshot %q not found", cleanSnap)
		}
		return os.RemoveAll(snapDir)

	default:
		return fmt.Errorf("unknown snapshot operation %q", operation)
	}
}

// CloneCoW creates an independent offline clone of a stopped reims-vmm VM using
// sparse disk copying under <dataRoot>/vms/linux-vmm/<cloneName>.
func (d *Driver) CloneCoW(ctx context.Context, sourceName, cloneName string, stdout, stderr io.Writer) error {
	_, err := d.CloneCoWWithInfo(ctx, sourceName, cloneName, stdout, stderr)
	return err
}

// CloneCoWWithInfo clones a stopped reims-vmm VM and returns its VMInfo.
func (d *Driver) CloneCoWWithInfo(ctx context.Context, sourceName, cloneName string, _, _ io.Writer) (driver.VMInfo, error) {
	unlock := d.lockVM(sourceName)
	defer unlock()

	srcCfg, srcDir, err := d.findOwnedVM(sourceName)
	if err != nil {
		return driver.VMInfo{}, err
	}
	if sess := d.getSession(srcCfg.Name); sess != nil && sess.client != nil && !sess.client.isDone() {
		return driver.VMInfo{}, fmt.Errorf("stop Linux VM %q before cloning", srcCfg.Name)
	}
	target := strings.TrimSpace(cloneName)
	if target == "" || !reVMName.MatchString(target) {
		return driver.VMInfo{}, fmt.Errorf("invalid clone VM name %q", cloneName)
	}
	if _, _, err := d.findOwnedVM(target); err == nil {
		return driver.VMInfo{}, fmt.Errorf("reims-vmm VM %q already exists", target)
	}
	cloneDir, err := CreateVMDirectory(d.dataRoot(), VMRoot, target, "")
	if err != nil {
		return driver.VMInfo{}, fmt.Errorf("create clone directory: %w", err)
	}
	created := createdPaths{cloneDir}
	cleanup := created.rollback

	if err := driver.WriteOwnerDriver(cloneDir, d.ID()); err != nil {
		cleanup()
		return driver.VMInfo{}, fmt.Errorf("write clone owner marker: %w", err)
	}
	created.add(filepath.Join(cloneDir, driver.OwnerMarkerFile))

	cloneCfg := srcCfg
	cloneCfg.Name = target
	cloneCfg.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	if len(srcCfg.Disks) > 0 {
		cloneCfg.Disks = append([]DiskConfig(nil), srcCfg.Disks...)
		for i, disk := range cloneCfg.Disks {
			if disk.ReadOnly || strings.TrimSpace(disk.Path) == "" {
				continue
			}
			dstDisk := filepath.Join(cloneDir, filepath.Base(disk.Path))
			if i == 0 && !isPathWithinRoot(disk.Path, srcDir) {
				dstDisk = filepath.Join(cloneDir, "disk.raw")
			}
			if err := distro.CopySparseFile(ctx, disk.Path, dstDisk); err != nil {
				cleanup()
				return driver.VMInfo{}, fmt.Errorf("clone disk %q: %w", disk.Path, err)
			}
			created.add(dstDisk)
			cloneCfg.Disks[i].Path = dstDisk
		}
	}
	if srcCfg.CloudInit != nil {
		ciCopy := *srcCfg.CloudInit
		hostname := sanitizeHostname(target)
		seedDir := filepath.Join(cloneDir, "cloud-init")
		if err := os.Mkdir(seedDir, 0o755); err != nil {
			cleanup()
			return driver.VMInfo{}, fmt.Errorf("create clone cloud-init directory: %w", err)
		}
		created.add(seedDir)
		if ciCopy.UserData != "" && isPathWithinRoot(ciCopy.UserData, srcDir) {
			dstUD := filepath.Join(cloneDir, "cloud-init", filepath.Base(ciCopy.UserData))
			raw, rerr := os.ReadFile(ciCopy.UserData)
			if rerr != nil {
				cleanup()
				return driver.VMInfo{}, fmt.Errorf("read source cloud-init user-data: %w", rerr)
			}
			updatedUD := rewriteCloudInitHostname(raw, hostname)
			if err := created.writeFile(dstUD, updatedUD, 0o644); err != nil {
				cleanup()
				return driver.VMInfo{}, fmt.Errorf("clone cloud-init user-data: %w", err)
			}
			ciCopy.UserData = dstUD
		}
		if ciCopy.MetaData != "" && isPathWithinRoot(ciCopy.MetaData, srcDir) {
			dstMD := filepath.Join(cloneDir, "cloud-init", filepath.Base(ciCopy.MetaData))
			md := fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\n", hostname, hostname)
			if err := created.writeFile(dstMD, []byte(md), 0o644); err != nil {
				cleanup()
				return driver.VMInfo{}, fmt.Errorf("clone cloud-init meta-data: %w", err)
			}
			ciCopy.MetaData = dstMD
		}
		cloneCfg.CloudInit = &ciCopy
	}
	for _, keyFile := range []struct {
		name string
		perm os.FileMode
	}{
		{name: "ssh_id_ed25519", perm: 0o600},
		{name: "ssh_id_ed25519.pub", perm: 0o644},
	} {
		srcKey := filepath.Join(srcDir, keyFile.name)
		raw, err := os.ReadFile(srcKey)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			cleanup()
			return driver.VMInfo{}, fmt.Errorf("read source %s: %w", keyFile.name, err)
		}
		if err := created.writeFile(filepath.Join(cloneDir, keyFile.name), raw, keyFile.perm); err != nil {
			cleanup()
			return driver.VMInfo{}, fmt.Errorf("clone %s: %w", keyFile.name, err)
		}
	}

	if err := driver.WriteVMRecord(cloneDir, configFilename, cloneCfg); err != nil {
		cleanup()
		return driver.VMInfo{}, fmt.Errorf("write clone config: %w", err)
	}
	return d.buildVMInfo(cloneCfg, cloneDir), nil
}

func rewriteCloudInitHostname(raw []byte, hostname string) []byte {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "hostname:") {
			lines[i] = "hostname: " + hostname
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
