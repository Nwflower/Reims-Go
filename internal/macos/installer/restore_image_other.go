//go:build !darwin

package installer

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LatestRestore fetches the newest supported VirtualMac2,1 macOS IPSW release.
func LatestRestore(ctx context.Context) (Release, error) {
	list, err := ListARM64RestoreReleases(ctx)
	if err != nil && len(list) == 0 {
		return Release{}, err
	}
	return PickARM64RestoreRelease(list, "latest")
}

func (c RestoreCache) Download(ctx context.Context, r Release, onUpdate func(Update)) (*Result, error) {
	name, err := validateIPSWReleaseURL(r, false)
	if err != nil {
		return nil, err
	}
	if r.Size > maxRestoreBytes {
		return nil, errors.New("Apple restore image exceeds the download size limit")
	}
	return c.download(ctx, r, name, restoreHTTPClient(), onUpdate)
}

func (c RestoreCache) download(ctx context.Context, r Release, name string, client *http.Client, onUpdate func(Update)) (*Result, error) {
	return c.withLockedDownload(ctx, onUpdate, func(dir string, onUpdate func(Update)) (*Result, error) {
		final := filepath.Join(dir, name)
		if info, err := os.Stat(final); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			if err := verifyIPSWFile(ctx, final, r); err == nil {
				return &Result{Image: final, Version: r.Version, Build: r.Build}, nil
			}
		}

		onUpdate(Update{Kind: KindStep, Message: "Downloading macOS " + r.Version + " restore image", Percent: -1})
		part := filepath.Join(dir, strings.TrimSuffix(name, ".ipsw")+".part.ipsw")
		if err := resumeIPSWFile(ctx, client, r.URL, part, r.Size, onUpdate); err != nil {
			return nil, err
		}
		onUpdate(Update{Kind: KindStep, Message: "Checking macOS restore image", Percent: -1})
		if err := verifyIPSWFile(ctx, part, r); err != nil {
			_ = os.Remove(part)
			_ = os.Remove(part + ".etag")
			return nil, err
		}
		if err := os.Rename(part, final); err != nil {
			return nil, err
		}
		_ = os.Remove(part + ".etag")
		return &Result{Image: final, Version: r.Version, Build: r.Build}, nil
	})
}

func resumeIPSWFile(ctx context.Context, client *http.Client, rawURL, partPath string, expectedSize int64, onUpdate func(Update)) error {
	var offset int64
	if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() {
		offset = st.Size()
		if expectedSize > 0 && offset == expectedSize {
			return nil
		}
		if expectedSize > 0 && offset > expectedSize {
			_ = os.Remove(partPath)
			_ = os.Remove(partPath + ".etag")
			offset = 0
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", ipswUserAgent)
	etagPath := partPath + ".etag"
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		if saved, err := os.ReadFile(etagPath); err == nil {
			if tag := strings.TrimSpace(string(saved)); tag != "" {
				req.Header.Set("If-Range", tag)
			}
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var f *os.File
	var total int64
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if offset == 0 {
			return errors.New("unexpected HTTP 206 without range request")
		}
		if resp.ContentLength > 0 {
			total = offset + resp.ContentLength
		} else {
			total = expectedSize
		}
		f, err = os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0o600)
	case http.StatusOK:
		offset = 0
		total = max(resp.ContentLength, expectedSize)
		f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	default:
		return fmt.Errorf("Apple restore download HTTP %d", resp.StatusCode)
	}
	if err != nil {
		return err
	}
	defer f.Close()

	if total > maxRestoreBytes {
		return errors.New("Apple restore image exceeds the download size limit")
	}
	if tag := strings.TrimSpace(resp.Header.Get("ETag")); tag != "" {
		_ = os.WriteFile(etagPath, []byte(tag), 0o600)
	}

	buf := make([]byte, 256<<10)
	done := offset
	lastReport := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if done+int64(n) > maxRestoreBytes {
				return errors.New("Apple restore image exceeded maximum allowed size")
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if total > 0 && (time.Since(lastReport) >= 250*time.Millisecond || done == total) {
				onUpdate(Update{Kind: KindProgress, Done: done, Total: total, Percent: float64(done) * 100 / float64(total)})
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	return f.Sync()
}

func verifyIPSWFile(ctx context.Context, filePath string, r Release) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return err
	}
	if r.Size > 0 && info.Size() != r.Size {
		return fmt.Errorf("IPSW size %d does not match expected %d bytes", info.Size(), r.Size)
	}
	if len(r.Digest) == 40 {
		got, err := fileSHA1Ctx(ctx, filePath)
		if err != nil {
			return err
		}
		if !strings.EqualFold(got, r.Digest) {
			return fmt.Errorf("IPSW SHA-1 %s does not match expected %s", got, r.Digest)
		}
	}
	manifest, err := InspectIPSWManifest(filePath)
	if err != nil {
		return err
	}
	if r.Version != "" && manifest.Version != r.Version {
		return fmt.Errorf("IPSW version %q does not match expected %q", manifest.Version, r.Version)
	}
	if r.Build != "" && manifest.Build != r.Build {
		return fmt.Errorf("IPSW build %q does not match expected %q", manifest.Build, r.Build)
	}
	if !manifest.HasVMA2 {
		return errors.New("IPSW does not support VirtualMac2,1")
	}
	return nil
}

func fileSHA1Ctx(ctx context.Context, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	buf := make([]byte, 256<<10)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
