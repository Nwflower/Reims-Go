package fyrun

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

type fyrunSnapshotRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	VMStateSize int64  `json:"vm_state_size"`
	DateSec     int64  `json:"date_sec"`
}

func parseSnapshotList(raw []byte) ([]driver.DiskSnapshot, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "[]" {
		return nil, nil
	}
	var rows []fyrunSnapshotRow
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		return nil, fmt.Errorf("parse fyrun snapshot list: %w", err)
	}
	out := make([]driver.DiskSnapshot, 0, len(rows))
	for _, r := range rows {
		out = append(out, driver.DiskSnapshot{
			ID:           r.ID,
			Name:         r.Name,
			CreatedAt:    r.DateSec,
			VMStateBytes: r.VMStateSize,
		})
	}
	return out, nil
}

// ListSnapshots lists internal QCOW2 snapshots using `fyrun img snapshot list --json`.
func (c ImgClient) ListSnapshots(ctx context.Context, diskPath string) ([]driver.DiskSnapshot, error) {
	out, err := c.runImg(ctx, 30*time.Second, "snapshot", "list", "--json", diskPath)
	if err != nil {
		return nil, err
	}
	return parseSnapshotList(out)
}

// RunSnapshot runs create, restore (apply), or delete on a stopped QCOW2 disk via `fyrun img snapshot`.
func (c ImgClient) RunSnapshot(ctx context.Context, operation, snapName, diskPath string) error {
	action, ok := map[string]string{
		"create":  "create",
		"restore": "apply",
		"delete":  "delete",
	}[operation]
	if !ok {
		return fmt.Errorf("unknown snapshot operation %q", operation)
	}
	_, err := c.runImg(ctx, 2*time.Minute, "snapshot", action, snapName, diskPath)
	return err
}
