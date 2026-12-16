package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

// EnsureBaseSystemRecovery downloads (or reuses cached) Apple BaseSystem.dmg
// and BaseSystem.chunklist for boardID into cacheDir, verifying Apple's CNKL
// signature and per-chunk SHA-256 checksums.
func EnsureBaseSystemRecovery(ctx context.Context, cacheDir, boardID string, onProgress func(done, total int64)) (dmgPath, chunklistPath string, err error) {
	if boardID == "" {
		boardID = "Mac-CFF7D910A743CAAF"
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", "", err
	}
	dmgPath = filepath.Join(cacheDir, "BaseSystem.dmg")
	chunklistPath = filepath.Join(cacheDir, "BaseSystem.chunklist")

	if clBytes, err := os.ReadFile(chunklistPath); err == nil {
		if cl, perr := parseSignedRecoveryChunklist(clBytes); perr == nil {
			if _, statErr := os.Stat(dmgPath); statErr == nil {
				if verifyRecoveryImage(ctx, dmgPath, cl) == nil {
					return dmgPath, chunklistPath, nil
				}
			}
		}
	}

	client := newDirectRecoveryHTTPClient()
	asset, err := fetchRecoveryAsset(ctx, client, osRecoveryBaseURL, boardID, "latest")
	if err != nil {
		asset, err = fetchRecoveryAsset(ctx, client, osRecoveryBaseURL, boardID, "default")
		if err != nil {
			return "", "", fmt.Errorf("fetch Apple recovery metadata (%s): %w", boardID, err)
		}
	}
	clBytes, err := fetchRecoveryChunklist(ctx, client, asset)
	if err != nil {
		return "", "", fmt.Errorf("download BaseSystem.chunklist: %w", err)
	}
	cl, err := parseSignedRecoveryChunklist(clBytes)
	if err != nil {
		return "", "", err
	}
	if err := atomicfile.Write(chunklistPath, clBytes, 0o644); err != nil {
		return "", "", err
	}

	dlClient := &http.Client{
		Transport:     client.Transport,
		CheckRedirect: client.CheckRedirect,
	}
	partPath := dmgPath + ".part"
	if err := downloadRecoveryFile(ctx, dlClient, asset.AssetURL, recoveryHeaders(asset.AssetToken), partPath, cl.TotalSize, onProgress); err != nil {
		return "", "", fmt.Errorf("download BaseSystem.dmg: %w", err)
	}
	if err := verifyRecoveryImage(ctx, partPath, cl); err != nil {
		_ = os.Remove(partPath)
		return "", "", fmt.Errorf("verify BaseSystem.dmg: %w", err)
	}
	if err := atomicfile.ReplaceFile(partPath, dmgPath); err != nil {
		return "", "", err
	}
	return dmgPath, chunklistPath, nil
}

func downloadRecoveryFile(ctx context.Context, client *http.Client, rawURL string, hdrs map[string]string, partPath string, totalSize int64, onProgress func(done, total int64)) error {
	var have int64
	if info, err := os.Stat(partPath); err == nil && info.Mode().IsRegular() {
		have = info.Size()
		if totalSize > 0 && have >= totalSize {
			if have == totalSize {
				return nil
			}
			_ = os.Remove(partPath)
			have = 0
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	for k, v := range hdrs {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		have = 0
	} else if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	flags := os.O_CREATE | os.O_WRONLY
	if have > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()

	buf := make([]byte, 1<<20)
	done := have
	if totalSize <= 0 && resp.ContentLength > 0 {
		totalSize = have + resp.ContentLength
	}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if onProgress != nil {
				onProgress(done, totalSize)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	return out.Close()
}
