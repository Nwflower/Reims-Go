//go:build darwin

package installer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/macos/applevz"
)

func LatestRestore(ctx context.Context) (Release, error) {
	image, err := applevz.New(applevz.Options{}).LatestRestoreImage(ctx)
	if err != nil {
		return Release{}, err
	}
	r := Release{Title: "macOS " + image.Version, Version: image.Version, Build: image.Build, URL: image.URL}
	if _, err := restoreFilename(r); err != nil {
		return Release{}, err
	}
	// Metadata only: the CDN may omit Content-Length or decline HEAD.
	if meta, err := restoreHeader(ctx, restoreHTTPClient(), r.URL); err == nil {
		r.Size = meta.size
	}
	return r, nil
}

func restoreFilename(r Release) (string, error) {
	u, err := url.Parse(r.URL)
	name := ipswImageName(r.Version, r.Build)
	if err != nil || !isHTTPSAppleCDNURL(u) || !ipswNamePattern.MatchString(name) || path.Base(u.Path) != name {
		return "", errors.New("Apple restore catalog returned an invalid image")
	}
	return name, nil
}

func (c RestoreCache) Download(ctx context.Context, r Release, onUpdate func(Update)) (*Result, error) {
	name, err := restoreFilename(r)
	if err != nil {
		return nil, err
	}
	client := restoreHTTPClient()
	if meta, err := restoreHeader(ctx, client, r.URL); err == nil {
		r.Size, r.Digest = meta.size, meta.digest
	}
	if r.Size > maxRestoreBytes {
		return nil, errors.New("Apple restore image exceeds the download size limit")
	}
	inspect := applevz.New(applevz.Options{}).InspectRestoreImage
	return c.download(ctx, r, name, client, inspect, onUpdate)
}

func (c RestoreCache) download(ctx context.Context, r Release, name string, client *http.Client,
	inspect func(context.Context, string) (applevz.RestoreImage, error), onUpdate func(Update)) (*Result, error) {
	return c.withLockedDownload(ctx, onUpdate, func(dir string, onUpdate func(Update)) (*Result, error) {
		onUpdate(Update{Kind: KindStep, Message: "Downloading macOS " + r.Version + " restore image", Percent: -1})
		final := filepath.Join(dir, name)
		part := filepath.Join(dir, strings.TrimSuffix(name, ".ipsw")+".part.ipsw")
		err := fetch.ResumeValidated(ctx, client, r.URL, final, part, maxRestoreBytes, func(done, total int64) {
			onUpdate(Update{Kind: KindProgress, Done: done, Total: total, Percent: float64(done) * 100 / float64(total)})
		}, func(ctx context.Context, file string) error {
			onUpdate(Update{Kind: KindStep, Message: "Checking macOS restore image", Percent: -1})
			if err := verifyRestoreFile(ctx, file, r.Size, r.Digest); err != nil {
				return err
			}
			image, err := inspect(ctx, file)
			if err != nil {
				return err
			}
			if !ipswNamePattern.MatchString(ipswImageName(image.Version, image.Build)) {
				return errors.New("Nivfold returned invalid or incomplete restore image metadata")
			}
			if image.Version != r.Version || image.Build != r.Build {
				return &fetch.InvalidDownloadError{Err: errors.New("downloaded restore image does not match the Apple catalog")}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return &Result{Image: final, Version: r.Version, Build: r.Build}, nil
	})
}

type restoreHeaders struct {
	size   int64
	digest string
}

func restoreHeader(ctx context.Context, client *http.Client, rawURL string) (restoreHeaders, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return restoreHeaders{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return restoreHeaders{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return restoreHeaders{}, fmt.Errorf("Apple restore metadata: HTTP %d", resp.StatusCode)
	}
	meta := restoreHeaders{size: max(0, resp.ContentLength)}
	if digest := resp.Header.Get("x-amz-meta-digest-sha256"); fetch.IsSHA256Hex(digest) {
		meta.digest = strings.ToLower(digest)
	}
	return meta, nil
}

func verifyRestoreFile(ctx context.Context, path string, size int64, digest string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if size > 0 && info.Size() != size {
		return &fetch.InvalidDownloadError{Err: errors.New("restore image size does not match Apple's download metadata")}
	}
	if digest == "" {
		return nil
	}
	got, err := fetch.FileSHA256Ctx(ctx, path)
	if err != nil {
		return err
	}
	if got != digest {
		return &fetch.InvalidDownloadError{Err: errors.New("restore image SHA-256 does not match Apple's download metadata")}
	}
	return nil
}
