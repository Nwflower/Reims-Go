package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/internal/version"
	"github.com/Nwflower/reims-go/pkg/archive"
)

// Download fetches info's release asset (.zip or .exe) into dir,
// checks it against GitHub's assets[].digest SHA-256, extracts the executable
// when a .zip archive was downloaded, and returns the executable path and its
// SHA-256 hash.
func Download(ctx context.Context, info version.UpdateInfo, dir string, onProgress fetch.Progress) (string, string, error) {
	want := strings.ToLower(strings.TrimSpace(info.AssetSHA256))
	if len(want) != 64 {
		return "", "", errors.New("missing or invalid release asset SHA-256 digest")
	}
	client := netproxy.NewClient()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	path, err := fetch.Resume(ctx, client, info.DownloadURL, filepath.Join(dir, info.AssetName), info.AssetSize, want, onProgress)
	if err != nil {
		return "", "", err
	}
	if strings.HasSuffix(strings.ToLower(path), ".zip") {
		exePath, exeSum, err := extractAppUpdateZip(path, dir)
		if err != nil {
			return "", "", err
		}
		return exePath, exeSum, nil
	}
	return path, want, nil
}

// extractAppUpdateZip extracts the single Windows executable from a verified
// release .zip into an exclusive staging directory and moves it into dir only
// after extraction succeeds, returning its path and SHA-256 digest.
func extractAppUpdateZip(zipPath, dir string) (string, string, error) {
	const maxUpdateExeBytes = 256 << 20 // 256 MiB safety cap against zip bombs
	stageDir, err := os.MkdirTemp(dir, ".update-extract-*")
	if err != nil {
		return "", "", fmt.Errorf("create update staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	var (
		picked   bool
		staged   string
		baseName string
		destHash string
	)
	err = archive.ExtractZip(zipPath, stageDir, archive.Options{
		MaxEntries:    256,
		MaxFiles:      1,
		MaxFileBytes:  maxUpdateExeBytes,
		MaxTotalBytes: maxUpdateExeBytes,
		FileMode:      0o755,
		Filter: func(cleanName string, _ os.FileInfo) (string, bool, error) {
			if picked || strings.Contains(cleanName, "/") {
				return "", false, nil
			}
			lower := strings.ToLower(cleanName)
			if !strings.HasSuffix(lower, ".exe") || strings.Contains(lower, "-cli-") {
				return "", false, nil
			}
			picked = true
			return cleanName, true, nil
		},
		OnFile: func(relPath string, absPath string, _ int64, sha256Hex string) error {
			baseName = relPath
			staged = absPath
			destHash = sha256Hex
			return nil
		},
	})
	if err != nil {
		return "", "", fmt.Errorf("extract update archive: %w", err)
	}
	if staged == "" {
		return "", "", errors.New("update archive does not contain a Windows executable")
	}
	destPath := filepath.Join(dir, baseName)
	if err := os.Rename(staged, destPath); err != nil {
		return "", "", fmt.Errorf("publish extracted update %s: %w", baseName, err)
	}
	return destPath, destHash, nil
}
