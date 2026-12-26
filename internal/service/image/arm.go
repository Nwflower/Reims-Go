package image

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	ARMImageBuild = "26B131"
	ARMImageName  = "UniversalMac_27.2.1_26B131_Restore.ipsw"
	armImageURL   = "https://updates.cdn-apple.com/2026FallFCS/c202a724-db7e-4d56-917b-110aa0226507/" + ARMImageName
	armImageSHA   = "233e85a09887579d47d0b195e7db72be7f204261059c6946f719acf6b300814f"
	ARMImageSize  = int64(25595954706)
)

func armImagePath(imagesDir string) string {
	return filepath.Join(imagesDir, "arm64", ARMImageName)
}

// CachedARMImagePath returns the path and size of the pinned ARM restore image
// under imagesDir when it exists as a regular file with the exact expected size.
func CachedARMImagePath(imagesDir string) (string, int64, error) {
	path := armImagePath(imagesDir)
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() != ARMImageSize {
		return "", 0, errors.New("downloaded ARM restore image is not available")
	}
	return path, info.Size(), nil
}

// RevealARMImage opens the data folder with the downloaded ARM restore image selected.
func RevealARMImage(dataRoot string) error {
	if dataRoot == "" {
		return errors.New("data folder is not usable")
	}
	path, _, err := CachedARMImagePath(filepath.Join(dataRoot, "images"))
	if err != nil {
		return err
	}
	return host.RevealFile(path)
}

// DownloadARMImage fetches the pinned ARM restore image from Apple into
// <imagesDir>/arm64/<ARMImageName>, validating redirects, SHA-256, and final size.
func DownloadARMImage(ctx context.Context, imagesDir string, onProgress func(done, total int64)) (string, error) {
	final := armImagePath(imagesDir)
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return "", err
	}
	client := netproxy.NewClient()
	client.Timeout = 0
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.Hostname() != "updates.cdn-apple.com" {
			return errors.New("ARM restore image download redirected outside Apple's update server")
		}
		return nil
	}
	path, err := fetch.ResumeDirect(ctx, client, armImageURL, final, ARMImageSize, armImageSHA, onProgress, fetch.ResumeOptions{
		MaxBytes:     ARMImageSize,
		StallTimeout: 45 * time.Second,
	})
	if err == nil {
		if info, statErr := os.Stat(path); statErr != nil {
			err = statErr
		} else if info.Size() != ARMImageSize {
			err = errors.New("ARM restore image size does not match the pinned build")
		}
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return "", err
	}
	return path, nil
}
