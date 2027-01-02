package arm64driver

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	// AmbrosiaVersion is the pinned Ambrosia vmapple boot firmware release.
	AmbrosiaVersion     = "0.1.5"
	AmbrosiaZipSHA256   = "46eebb6dd82b0a7890480590c6c3fddbfff159c303aaf64ddc3c5e6709f9491a"
	AmbrosiaImageSHA256 = "c3ea1295e50c8d700fc277dbb307c67817c4bb7ef07b27b759c45cf12d29444d"
	ambrosiaZipLimit    = 16 << 20
	ambrosiaReleaseURL  = "https://github.com/steelbrain/ambrosia/releases/download/v" + AmbrosiaVersion + "/ambrosia-" + AmbrosiaVersion + ".zip"
)

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func ambrosiaCachePath(cacheDir string) string {
	return filepath.Join(cacheDir, "ambrosia", "ambrosia-"+AmbrosiaVersion+".bin")
}

// EnsureAmbrosiaFirmware returns a verified Ambrosia boot firmware image, using
// REIMS_ARM64_FIRMWARE if set, else checking the cache and downloading the
// pinned release when absent or mismatched.
func EnsureAmbrosiaFirmware(ctx context.Context, cacheDir string) (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("REIMS_ARM64_FIRMWARE")); envPath != "" {
		abs, err := filepath.Abs(envPath)
		if err != nil {
			return "", err
		}
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return "", fmt.Errorf("REIMS_ARM64_FIRMWARE is not a readable regular file: %s", abs)
		}
		return abs, nil
	}
	client := netproxy.NewClient()
	client.Timeout = 90 * time.Second
	return ensureAmbrosiaFirmwareFrom(ctx, cacheDir, client, ambrosiaReleaseURL, AmbrosiaZipSHA256, AmbrosiaImageSHA256)
}

func ensureAmbrosiaFirmwareFrom(ctx context.Context, cacheDir string, client *http.Client, url, zipSHA, imgSHA string) (string, error) {
	if strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("missing cache directory for Ambrosia firmware")
	}
	target := ambrosiaCachePath(cacheDir)
	if existing, err := os.ReadFile(target); err == nil && strings.EqualFold(sha256HexBytes(existing), imgSHA) {
		return target, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download Ambrosia %s: %w", AmbrosiaVersion, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download Ambrosia %s: HTTP %d", AmbrosiaVersion, resp.StatusCode)
	}
	zipBytes, err := io.ReadAll(io.LimitReader(resp.Body, ambrosiaZipLimit+1))
	if err != nil {
		return "", fmt.Errorf("read Ambrosia %s zip: %w", AmbrosiaVersion, err)
	}
	if int64(len(zipBytes)) > ambrosiaZipLimit {
		return "", fmt.Errorf("Ambrosia %s zip exceeds %d bytes", AmbrosiaVersion, ambrosiaZipLimit)
	}
	if got := sha256HexBytes(zipBytes); !strings.EqualFold(got, zipSHA) {
		return "", fmt.Errorf("Ambrosia %s zip SHA-256 mismatch: got %s, want %s", AmbrosiaVersion, got, zipSHA)
	}
	imgBytes, err := extractAmbrosiaFromZip(zipBytes, imgSHA)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	if err := atomicfile.Write(target, imgBytes, 0o600); err != nil {
		return "", err
	}
	return target, nil
}

func extractAmbrosiaFromZip(zipBytes []byte, wantSHA string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("open Ambrosia zip: %w", err)
	}
	wantName := "ambrosia-" + AmbrosiaVersion + "/ambrosia.bin"
	for _, f := range zr.File {
		if f.Name != wantName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		img, readErr := io.ReadAll(io.LimitReader(rc, ambrosiaZipLimit+1))
		_ = rc.Close()
		if readErr != nil {
			return nil, readErr
		}
		if got := sha256HexBytes(img); !strings.EqualFold(got, wantSHA) {
			return nil, fmt.Errorf("Ambrosia %s image SHA-256 mismatch: got %s, want %s", AmbrosiaVersion, got, wantSHA)
		}
		return img, nil
	}
	return nil, fmt.Errorf("Ambrosia zip missing %s", wantName)
}
