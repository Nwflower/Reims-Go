package reims

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

// DiskSnapshot describes one internal qcow2 snapshot returned by `qemu-img info --output=json`.
type DiskSnapshot struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CreatedAt    int64  `json:"created_at"`     // Unix seconds
	VMStateBytes int64  `json:"vm_state_bytes"` // 0 for offline disk-only snapshots
}

type qemuImgInfoJSON struct {
	Format    string `json:"format"`
	Snapshots []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		VMStateSize int64  `json:"vm-state-size"`
		DateSec     int64  `json:"date-sec"`
	} `json:"snapshots"`
}

// ParseDiskSnapshotsJSON parses `qemu-img info --output=json` output.
func ParseDiskSnapshotsJSON(raw []byte) (string, []DiskSnapshot, error) {
	var info qemuImgInfoJSON
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", nil, fmt.Errorf("parse qemu-img info json: %w", err)
	}
	out := make([]DiskSnapshot, 0, len(info.Snapshots))
	for _, s := range info.Snapshots {
		out = append(out, DiskSnapshot{
			ID:           s.ID,
			Name:         s.Name,
			CreatedAt:    s.DateSec,
			VMStateBytes: s.VMStateSize,
		})
	}
	return strings.ToLower(strings.TrimSpace(info.Format)), out, nil
}

// ListDiskSnapshots lists internal qcow2 snapshots via `qemu-img info --output=json`.
func ListDiskSnapshots(ctx context.Context, qemuImgPath string, env []string, diskPath string) ([]DiskSnapshot, error) {
	if _, err := os.Stat(qemuImgPath); err != nil {
		return nil, fmt.Errorf("qemu-img not found in runtime (%s): %w", qemuImgPath, err)
	}
	cmd := exec.CommandContext(ctx, qemuImgPath, "info", "--output=json", diskPath)
	host.HideConsole(cmd)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("qemu-img info %s: %s", filepath.Base(diskPath), msg)
		}
		return nil, fmt.Errorf("qemu-img info %s: %w", filepath.Base(diskPath), err)
	}
	format, snaps, err := ParseDiskSnapshotsJSON(stdout.Bytes())
	if err != nil {
		return nil, err
	}
	if format != "qcow2" {
		return nil, nil
	}
	if err := recoverSnapshotNames(diskPath, snaps); err != nil {
		return nil, fmt.Errorf("read snapshot names from %s: %w", filepath.Base(diskPath), err)
	}
	return snaps, nil
}

// RunDiskSnapshot executes `qemu-img snapshot <flag> <snapName> <diskPath>`
// where flag is "-c" (create), "-a" (apply/restore), or "-d" (delete).
func RunDiskSnapshot(ctx context.Context, qemuImgPath string, env []string, flag, snapName, diskPath string) error {
	if _, err := os.Stat(qemuImgPath); err != nil {
		return fmt.Errorf("qemu-img not found in runtime (%s): %w", qemuImgPath, err)
	}
	snapName, err := driver.ValidateSnapshotName(snapName)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, qemuImgPath, "snapshot", flag, snapName, diskPath)
	host.HideConsole(cmd)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("qemu-img snapshot %s %q: %s", flag, snapName, msg)
		}
		return fmt.Errorf("qemu-img snapshot %s %q: %w", flag, snapName, err)
	}
	return nil
}
