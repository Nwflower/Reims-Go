package installer

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
)

//go:embed helper_install.sh
var rawHelperInstallScript string

// HelperInstallScript returns the shell script placed on /Volumes/REIMSHELP.
// It unpacks InstallApp.tar directly with BSD tar (no `installer` or `pkgutil`
// required in macOS Recovery), copies InstallAssistant.pkg as SharedSupport.dmg,
// and launches startosinstall.
func HelperInstallScript() []byte {
	return []byte(strings.ReplaceAll(rawHelperInstallScript, "\r\n", "\n"))
}

// BlankDiskBytes returns the size of a completely unallocated standalone
// system image. A missing partition table alone cannot establish this in Recovery.
// Zero leaves explicit selection available but disables automatic formatting.
func BlankDiskBytes(ctx context.Context, qemuImg string, env []string, disk string) uint64 {
	if host.IsWindowsRawDevicePath(disk) {
		return 0
	}
	if _, backing, err := host.ReadQCOW2BackingPath(disk); err != nil || backing {
		return 0
	}
	cmd := exec.CommandContext(ctx, qemuImg, "map", "-f", "qcow2", "--output=json", disk)
	host.HideConsole(cmd)
	cmd.Env = env
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0
	}
	if err := cmd.Start(); err != nil {
		return 0
	}
	// A new image has a single extent. Do not buffer a used disk's entire map.
	const maxMapBytes = 4096
	data, err := io.ReadAll(io.LimitReader(out, maxMapBytes+1))
	_ = out.Close()
	if cmd.Wait() != nil || err != nil || len(data) > maxMapBytes {
		return 0
	}
	return blankExtentBytes(data)
}

type diskMapExtent struct {
	Start   *uint64 `json:"start"`
	Length  uint64  `json:"length"`
	Depth   *uint64 `json:"depth"`
	Present *bool   `json:"present"`
	Zero    *bool   `json:"zero"`
	Data    *bool   `json:"data"`
}

func (e diskMapExtent) isBlankAt(expectedStart uint64) bool {
	return e.Start != nil && *e.Start == expectedStart &&
		e.Length > 0 &&
		e.Depth != nil && *e.Depth == 0 &&
		e.Zero != nil && *e.Zero &&
		e.Present != nil && !*e.Present &&
		e.Data != nil && !*e.Data
}

func blankExtentBytes(data []byte) uint64 {
	// Missing or null fields must not count as evidence that an image is empty.
	var extents []diskMapExtent
	if json.Unmarshal(data, &extents) != nil || len(extents) == 0 {
		return 0
	}
	var total uint64
	for _, ext := range extents {
		if !ext.isBlankAt(total) || total+ext.Length < total {
			return 0
		}
		total += ext.Length
	}
	return total
}

// BlankDiskVerifier verifies via FyRun (`fyrun img map --json`) or an injected
// check callback (such as fyrun.ImgClient.IsBlankDisk) that a standalone disk
// image is completely unallocated before enabling offline installer auto-wipe.
// Every error, missing binary, backing file, or ambiguous field fails closed.
type BlankDiskVerifier struct {
	FyRunExe    string
	CheckBlank  func(ctx context.Context, path string) (bool, error)
	InspectSize func(ctx context.Context, path string) (uint64, error)
	runHidden   func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
}

func (v BlankDiskVerifier) runner() func(context.Context, []string, string, ...string) ([]byte, error) {
	if v.runHidden != nil {
		return v.runHidden
	}
	return host.RunHidden
}

func isEligibleStandaloneDisk(disk string) bool {
	if strings.TrimSpace(disk) == "" || host.IsWindowsRawDevicePath(disk) {
		return false
	}
	_, backing, err := host.ReadQCOW2BackingPath(disk)
	return err == nil && !backing
}

// IsBlankDisk reports whether disk is a completely unallocated standalone image.
// It fails closed (false) if fyrun is missing, `img map --json` errors, or the
// disk is non-blank / has a backing file / is a raw device.
func (v BlankDiskVerifier) IsBlankDisk(ctx context.Context, disk string) bool {
	if !isEligibleStandaloneDisk(disk) {
		return false
	}
	if v.CheckBlank != nil {
		blank, err := v.CheckBlank(ctx, disk)
		return err == nil && blank
	}
	return v.mapBlankBytes(ctx, disk) > 0
}

// BlankDiskBytes returns the virtual byte size of a verified blank standalone
// system image using FyRun, or 0 whenever the disk is non-blank, linked, raw,
// or cannot be verified with certainty.
func (v BlankDiskVerifier) BlankDiskBytes(ctx context.Context, disk string) uint64 {
	if !isEligibleStandaloneDisk(disk) {
		return 0
	}
	if v.CheckBlank != nil {
		blank, err := v.CheckBlank(ctx, disk)
		if err != nil || !blank {
			return 0
		}
		if v.InspectSize != nil {
			sz, err := v.InspectSize(ctx, disk)
			if err != nil {
				return 0
			}
			return sz
		}
		if usage, err := host.InspectDiskUsage(disk); err == nil {
			return usage.VirtualBytes
		}
		return 0
	}
	return v.mapBlankBytes(ctx, disk)
}

func (v BlankDiskVerifier) mapBlankBytes(ctx context.Context, disk string) uint64 {
	exe := strings.TrimSpace(v.FyRunExe)
	if exe == "" {
		return 0
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	out, err := v.runner()(ctx, nil, exe, "img", "map", "--json", disk)
	if err != nil {
		return 0
	}
	return blankExtentBytes(out)
}

// EnsureOfflineHelperImage prepares (or reuses from cache) a small HFS Plus
// helper disk image containing InstallApp.tar + install.sh extracted from an
// offline installer image's InstallAssistant.pkg Payload.
func EnsureOfflineHelperImage(xdgCacheDir, offlineImgPath string, blankBytes uint64) (string, error) {
	info, err := os.Stat(offlineImgPath)
	if err != nil {
		return "", fmt.Errorf("stat offline installer: %w", err)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|v8|%d", filepath.Base(offlineImgPath), info.Size(), info.ModTime().UnixNano(), blankBytes)))
	key := hex.EncodeToString(sum[:8])
	helperDir := filepath.Join(xdgCacheDir, "reims-go", "offline-helpers")
	helperPath := filepath.Join(helperDir, fmt.Sprintf("reims-helper-%s.img", key))
	if st, err := os.Stat(helperPath); err == nil && st.Size() > 0 {
		return helperPath, nil
	}

	f, err := os.Open(offlineImgPath)
	if err != nil {
		return "", fmt.Errorf("open offline installer: %w", err)
	}
	defer f.Close()

	pkgOff, pkgSize, err := FindFileInHFSPlusImage(f, "InstallAssistant.pkg")
	if err != nil {
		return "", fmt.Errorf("locate InstallAssistant.pkg: %w", err)
	}

	if err := os.MkdirAll(helperDir, 0o755); err != nil {
		return "", err
	}
	tarFile, err := os.CreateTemp(helperDir, "installapp-*.tar")
	if err != nil {
		return "", err
	}
	tarPath := tarFile.Name()
	defer os.Remove(tarPath)

	if err := ExtractPkgPayloadToTar(f, pkgOff, pkgSize, tarFile); err != nil {
		_ = tarFile.Close()
		return "", fmt.Errorf("extract InstallAssistant.pkg payload: %w", err)
	}
	if err := tarFile.Close(); err != nil {
		return "", err
	}
	tarInfo, err := os.Stat(tarPath)
	if err != nil {
		return "", err
	}
	script := strings.Replace(string(HelperInstallScript()), "BLANK_BYTES=0", fmt.Sprintf("BLANK_BYTES=%d", blankBytes), 1)

	files := []HFSFile{
		{
			Name: "InstallApp.tar",
			Mode: 0o100644,
			Size: tarInfo.Size(),
			Open: func() (io.ReadCloser, error) { return os.Open(tarPath) },
		},
		{
			Name: "install.sh",
			Mode: 0o100755,
			Size: int64(len(script)),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(script)), nil },
		},
	}
	if err := BuildHFSPlusDiskImage(helperPath, "REIMSHELP", files); err != nil {
		return "", fmt.Errorf("build helper disk image: %w", err)
	}
	return helperPath, nil
}
