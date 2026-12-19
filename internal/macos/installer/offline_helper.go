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

func blankExtentBytes(data []byte) uint64 {
	// Missing or null fields must not count as evidence that an image is empty.
	var extents []struct {
		Start, Depth  *uint64
		Length        uint64
		Zero          bool
		Present, Data *bool
	}
	if json.Unmarshal(data, &extents) != nil || len(extents) != 1 {
		return 0
	}
	e := extents[0]
	if e.Start == nil || *e.Start != 0 || e.Depth == nil || *e.Depth != 0 ||
		!e.Zero || e.Present == nil || *e.Present || e.Data == nil || *e.Data {
		return 0
	}
	return e.Length
}

// EnsureOfflineHelperImage prepares (or reuses from cache) a small HFS Plus
// helper disk image containing InstallApp.tar + install.sh extracted from an
// offline installer image's InstallAssistant.pkg Payload.
func EnsureOfflineHelperImage(xdgCacheDir, offlineImgPath string, blankBytes uint64) (string, error) {
	info, err := os.Stat(offlineImgPath)
	if err != nil {
		return "", fmt.Errorf("stat offline installer: %w", err)
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|v7|%d", filepath.Base(offlineImgPath), info.Size(), info.ModTime().UnixNano(), blankBytes)))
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
