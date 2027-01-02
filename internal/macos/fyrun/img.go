package fyrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
)

// runImgHidden is the subprocess runner used by all `fyrun img` commands.
// Overridden only in unit tests.
var runImgHidden = host.RunHidden

// ImgClient wraps `fyrun img` disk image maintenance subcommands.
type ImgClient struct {
	Exe string
}

// ImageInfo mirrors the JSON output of `fyrun img info --json`.
type ImageInfo struct {
	Format            string  `json:"format"`
	VirtualSize       uint64  `json:"virtual_size"`
	FileSize          uint64  `json:"file_size"`
	ClusterSize       *uint64 `json:"cluster_size,omitempty"`
	Version           *uint32 `json:"version,omitempty"`
	BackingFile       *string `json:"backing_file,omitempty"`
	AllocatedClusters uint64  `json:"allocated_clusters"`
}

// ImgCreateOptions configures `fyrun img create`.
type ImgCreateOptions struct {
	Path        string
	Size        string
	Format      string // optional: "qcow2" or "raw"
	ClusterBits int    // optional: 9..=21
	Backing     string // optional backing file path
	BackingRoot string // optional confinement directory (requires Backing)
	Overwrite   bool
}

// ImgConvertOptions configures `fyrun img convert`.
type ImgConvertOptions struct {
	Src         string
	Dst         string
	SrcFormat   string // optional: "raw" or "qcow2"
	DstFormat   string // required: "raw" or "qcow2"
	ClusterBits int    // optional: 9..=21
	Overwrite   bool
	Compact     bool
}

// ImageCheckResult mirrors the JSON output of `fyrun img check --json`.
type ImageCheckResult struct {
	Format            *string  `json:"format"`
	Valid             bool     `json:"valid"`
	Errors            []string `json:"errors"`
	AllocatedClusters uint64   `json:"allocated_clusters"`
	SnapshotCount     uint64   `json:"snapshot_count"`
}

// ImgRebaseOptions configures metadata-only `fyrun img rebase -u`.
type ImgRebaseOptions struct {
	Path          string
	Backing       string // empty clears backing file metadata
	BackingFormat string // optional: "raw" or "qcow2" (only when Backing != "")
}

// ImageMapExtent mirrors one extent in `fyrun img map --json`.
type ImageMapExtent struct {
	Start   *uint64 `json:"start"`
	Length  uint64  `json:"length"`
	Depth   *uint64 `json:"depth"`
	Present *bool   `json:"present"`
	Zero    *bool   `json:"zero"`
	Data    *bool   `json:"data"`
	Offset  *uint64 `json:"offset,omitempty"`
}

func (c ImgClient) runImg(ctx context.Context, defaultTimeout time.Duration, args ...string) ([]byte, error) {
	if strings.TrimSpace(c.Exe) == "" {
		return nil, errors.New("missing fyrun executable path")
	}
	if len(args) == 0 {
		return nil, errors.New("missing fyrun img subcommand")
	}
	if defaultTimeout > 0 {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
			defer cancel()
		}
	}
	fullArgs := make([]string, 0, len(args)+1)
	fullArgs = append(fullArgs, "img")
	fullArgs = append(fullArgs, args...)
	out, err := runImgHidden(ctx, nil, c.Exe, fullArgs...)
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return out, fmt.Errorf("fyrun img %s: %s: %w", args[0], msg, err)
		}
		return out, fmt.Errorf("fyrun img %s: %w", args[0], err)
	}
	return out, nil
}

func validateImgFormat(raw, flag string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "qcow2":
		return "qcow2", nil
	case "raw":
		return "raw", nil
	default:
		return "", fmt.Errorf("invalid %s image format %q (expected qcow2 or raw)", flag, raw)
	}
}

func validateClusterBits(bits int) error {
	if bits != 0 && (bits < 9 || bits > 21) {
		return fmt.Errorf("invalid cluster_bits %d (expected 9..=21)", bits)
	}
	return nil
}

// Info inspects a disk image via `fyrun img info --json`.
func (c ImgClient) Info(ctx context.Context, path string) (ImageInfo, error) {
	if strings.TrimSpace(path) == "" {
		return ImageInfo{}, errors.New("img info requires an image path")
	}
	out, err := c.runImg(ctx, 30*time.Second, "info", "--json", path)
	if err != nil {
		return ImageInfo{}, err
	}
	var info ImageInfo
	if err := json.Unmarshal(bytes.TrimSpace(out), &info); err != nil {
		return ImageInfo{}, fmt.Errorf("parse fyrun img info: %w", err)
	}
	return info, nil
}

// Create creates a new QCOW2 or RAW disk image via `fyrun img create`.
func (c ImgClient) Create(ctx context.Context, opts ImgCreateOptions) error {
	if strings.TrimSpace(opts.Path) == "" || strings.TrimSpace(opts.Size) == "" {
		return errors.New("img create requires path and size")
	}
	if err := validateClusterBits(opts.ClusterBits); err != nil {
		return err
	}
	if strings.TrimSpace(opts.BackingRoot) != "" && strings.TrimSpace(opts.Backing) == "" {
		return errors.New("img create --backing-root requires --backing")
	}
	args := []string{"create"}
	if strings.TrimSpace(opts.Format) != "" {
		f, err := validateImgFormat(opts.Format, "-f")
		if err != nil {
			return err
		}
		args = append(args, "-f", f)
	}
	if opts.ClusterBits > 0 {
		args = append(args, "--cluster-bits", strconv.Itoa(opts.ClusterBits))
	}
	if strings.TrimSpace(opts.Backing) != "" {
		args = append(args, "--backing", opts.Backing)
		if strings.TrimSpace(opts.BackingRoot) != "" {
			args = append(args, "--backing-root", opts.BackingRoot)
		}
	}
	if opts.Overwrite {
		args = append(args, "--overwrite")
	}
	args = append(args, opts.Path, opts.Size)
	_, err := c.runImg(ctx, 2*time.Minute, args...)
	return err
}

// Convert converts a disk image via `fyrun img convert`.
func (c ImgClient) Convert(ctx context.Context, opts ImgConvertOptions) error {
	if strings.TrimSpace(opts.Src) == "" || strings.TrimSpace(opts.Dst) == "" {
		return errors.New("img convert requires src and dst paths")
	}
	dstFmt, err := validateImgFormat(opts.DstFormat, "-O")
	if err != nil {
		return err
	}
	if err := validateClusterBits(opts.ClusterBits); err != nil {
		return err
	}
	args := []string{"convert"}
	if strings.TrimSpace(opts.SrcFormat) != "" {
		srcFmt, err := validateImgFormat(opts.SrcFormat, "-f")
		if err != nil {
			return err
		}
		args = append(args, "-f", srcFmt)
	}
	args = append(args, "-O", dstFmt)
	if opts.ClusterBits > 0 {
		args = append(args, "--cluster-bits", strconv.Itoa(opts.ClusterBits))
	}
	if opts.Overwrite {
		args = append(args, "--overwrite")
	}
	if opts.Compact {
		args = append(args, "--compact")
	}
	args = append(args, opts.Src, opts.Dst)
	_, err = c.runImg(ctx, 0, args...)
	return err
}

// Check checks disk image structural integrity via `fyrun img check --json`.
// When FyRun exits non-zero because corruption errors were reported in valid
// JSON output, Check returns the parsed report with Valid == false.
func (c ImgClient) Check(ctx context.Context, path string) (ImageCheckResult, error) {
	if strings.TrimSpace(path) == "" {
		return ImageCheckResult{}, errors.New("img check requires an image path")
	}
	out, runErr := c.runImg(ctx, 5*time.Minute, "check", "--json", path)
	var res ImageCheckResult
	decoded := decodeLeadingJSONObject(out, &res) == nil
	if runErr == nil {
		if !decoded {
			return ImageCheckResult{}, fmt.Errorf("parse fyrun img check: invalid JSON output")
		}
		return res, nil
	}
	if decoded && !res.Valid {
		return res, nil
	}
	return ImageCheckResult{}, runErr
}

func decodeLeadingJSONObject(raw []byte, dst any) error {
	idx := bytes.IndexByte(raw, '{')
	if idx < 0 {
		return errors.New("no JSON object found")
	}
	dec := json.NewDecoder(bytes.NewReader(raw[idx:]))
	return dec.Decode(dst)
}

// Resize resizes a disk image via `fyrun img resize <path> <size|+delta>`.
func (c ImgClient) Resize(ctx context.Context, path, size string) error {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(size) == "" {
		return errors.New("img resize requires path and size")
	}
	_, err := c.runImg(ctx, 2*time.Minute, "resize", path, size)
	return err
}

// Rebase updates or clears QCOW2 backing file metadata via `fyrun img rebase -u`.
func (c ImgClient) Rebase(ctx context.Context, opts ImgRebaseOptions) error {
	if strings.TrimSpace(opts.Path) == "" {
		return errors.New("img rebase requires an image path")
	}
	if opts.Backing == "" && strings.TrimSpace(opts.BackingFormat) != "" {
		return errors.New("img rebase cannot set backing format when clearing backing")
	}
	args := []string{"rebase", "-u", "-b", opts.Backing}
	if strings.TrimSpace(opts.BackingFormat) != "" {
		f, err := validateImgFormat(opts.BackingFormat, "-F")
		if err != nil {
			return err
		}
		args = append(args, "-F", f)
	}
	args = append(args, opts.Path)
	_, err := c.runImg(ctx, 30*time.Second, args...)
	return err
}

// Compact compacts a QCOW2 image in place via `fyrun img compact`.
func (c ImgClient) Compact(ctx context.Context, path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("img compact requires an image path")
	}
	_, err := c.runImg(ctx, 0, "compact", path)
	return err
}

// Map returns block allocation extents via `fyrun img map --json`.
func (c ImgClient) Map(ctx context.Context, path string) ([]ImageMapExtent, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("img map requires an image path")
	}
	out, err := c.runImg(ctx, 60*time.Second, "map", "--json", path)
	if err != nil {
		return nil, err
	}
	var extents []ImageMapExtent
	if err := json.Unmarshal(bytes.TrimSpace(out), &extents); err != nil {
		return nil, fmt.Errorf("parse fyrun img map: %w", err)
	}
	return extents, nil
}

// IsBlankDisk reports whether path is a completely unallocated standalone disk
// image. It fails closed (returns false) on raw devices, backing chains,
// missing/ambiguous map fields, or whenever `fyrun img map` is unsupported or errors.
func (c ImgClient) IsBlankDisk(ctx context.Context, path string) (bool, error) {
	if strings.TrimSpace(path) == "" || host.IsWindowsRawDevicePath(path) {
		return false, nil
	}
	if _, hasBacking, err := host.ReadQCOW2BackingPath(path); err != nil {
		return false, err
	} else if hasBacking {
		return false, nil
	}
	extents, err := c.Map(ctx, path)
	if err != nil {
		return false, err
	}
	return isBlankExtents(extents), nil
}

func isBlankExtents(extents []ImageMapExtent) bool {
	if len(extents) == 0 {
		return false
	}
	var offset uint64
	for _, e := range extents {
		if e.Start == nil || *e.Start != offset || e.Length == 0 ||
			e.Depth == nil || *e.Depth != 0 ||
			e.Zero == nil || !*e.Zero ||
			e.Present == nil || *e.Present ||
			e.Data == nil || *e.Data {
			return false
		}
		if offset+e.Length < offset {
			return false
		}
		offset += e.Length
	}
	return offset > 0
}
