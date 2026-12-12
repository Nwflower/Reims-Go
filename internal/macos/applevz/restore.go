package applevz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"time"
)

// RestoreImage is metadata from the framework, not an installer or a user URL.
type RestoreImage struct {
	Version string `json:"version"`
	Build   string `json:"build"`
	URL     string `json:"url,omitempty"`
}

// ErrRestoreCatalogUnsupported distinguishes old runners from network failure.
var ErrRestoreCatalogUnsupported = errors.New("this Nivfold build does not support restore image downloads")

// LatestRestoreImage queries Apple via Nivfold without transferring the image.
func (d *Driver) LatestRestoreImage(ctx context.Context) (RestoreImage, error) {
	probe, err := d.runProbe(ctx)
	if err != nil {
		return RestoreImage{}, err
	}
	if !slices.Contains(probe.Capabilities, "restore-image") || !slices.Contains(probe.Capabilities, "inspect-restore-image") {
		return RestoreImage{}, ErrRestoreCatalogUnsupported
	}
	return d.queryRestoreImage(ctx, 40*time.Second, "restore-image")
}

// InspectRestoreImage uses the framework to read a local image and check host compatibility.
func (d *Driver) InspectRestoreImage(ctx context.Context, path string) (RestoreImage, error) {
	return d.queryRestoreImage(ctx, 2*time.Minute, "inspect-restore-image", "--ipsw", path)
}

func (d *Driver) queryRestoreImage(ctx context.Context, limit time.Duration, command string, args ...string) (RestoreImage, error) {
	var result RestoreImage
	path, err := d.verifiedRunner(ctx)
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, append([]string{command}, args...)...)
	var stdout, stderr outputTail
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return result, fmt.Errorf("Nivfold %s: %w", command, commandError(ctx, err, &stderr))
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		return result, fmt.Errorf("decode Nivfold restore image metadata: %w", err)
	}
	return result, nil
}
