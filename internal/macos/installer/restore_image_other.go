//go:build !darwin

package installer

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

// LatestRestore fetches the newest supported VirtualMac2,1 macOS IPSW release.
func LatestRestore(ctx context.Context) (Release, error) {
	list, err := ListARM64RestoreReleases(ctx)
	if err != nil && len(list) == 0 {
		return Release{}, err
	}
	return PickARM64RestoreRelease(list, "latest")
}

func hasValidIPSWDigest(digest string) bool {
	return isHexDigest(digest, 40) || isHexDigest(digest, 64)
}

func (c RestoreCache) Download(ctx context.Context, r Release, onUpdate func(Update)) (*Result, error) {
	name, err := validateIPSWReleaseURL(r, false)
	if err != nil {
		return nil, err
	}
	client := restoreHTTPClient()
	if r.Size == 0 || !hasValidIPSWDigest(r.Digest) {
		if meta, err := restoreHeader(ctx, client, r.URL); err == nil {
			if r.Size == 0 && meta.size > 0 {
				r.Size = meta.size
			}
			if !hasValidIPSWDigest(r.Digest) && meta.digest != "" {
				r.Digest = meta.digest
			}
		}
	}
	if r.Size > maxRestoreBytes {
		return nil, errors.New("Apple restore image exceeds the download size limit")
	}
	return c.download(ctx, r, name, client, onUpdate)
}

func (c RestoreCache) download(ctx context.Context, r Release, name string, client *http.Client, onUpdate func(Update)) (*Result, error) {
	if !hasValidIPSWDigest(r.Digest) {
		if meta, err := restoreHeader(ctx, client, r.URL); err == nil && meta.digest != "" {
			r.Digest = meta.digest
			if r.Size == 0 && meta.size > 0 {
				r.Size = meta.size
			}
		}
	}
	if !hasValidIPSWDigest(r.Digest) {
		return nil, errors.New("Apple restore image is missing a verified SHA-1 or SHA-256 digest")
	}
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
			if ctx.Err() == nil {
				_ = os.Remove(part)
				_ = os.Remove(part + ".etag")
			}
			return nil, err
		}
		if err := os.Rename(part, final); err != nil {
			return nil, err
		}
		_ = os.Remove(part + ".etag")
		return &Result{Image: final, Version: r.Version, Build: r.Build}, nil
	})
}

func isStrongETag(tag string) bool {
	return len(tag) >= 2 && len(tag) <= 1024 && tag[0] == '"' && tag[len(tag)-1] == '"'
}

func discardIPSWPartial(partPath string) {
	_ = os.Remove(partPath)
	_ = os.Remove(partPath + ".etag")
}

func resumeIPSWFile(ctx context.Context, client *http.Client, rawURL, partPath string, expectedSize int64, onUpdate func(Update)) error {
	etagPath := partPath + ".etag"
	var offset int64
	var savedETag string
	if st, err := os.Stat(partPath); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
		if rawTag, err := os.ReadFile(etagPath); err == nil {
			if tag := strings.TrimSpace(string(rawTag)); isStrongETag(tag) && (expectedSize <= 0 || st.Size() <= expectedSize) {
				offset, savedETag = st.Size(), tag
			}
		}
		if offset == 0 {
			discardIPSWPartial(partPath)
		}
	}
	retry, err := transferIPSWAttempt(ctx, client, rawURL, partPath, etagPath, savedETag, offset, expectedSize, onUpdate)
	if retry && err == nil {
		discardIPSWPartial(partPath)
		_, err = transferIPSWAttempt(ctx, client, rawURL, partPath, etagPath, "", 0, expectedSize, onUpdate)
	}
	return err
}

func transferIPSWAttempt(
	ctx context.Context,
	client *http.Client,
	rawURL, partPath, etagPath, savedETag string,
	offset, expectedSize int64,
	onUpdate func(Update),
) (retryFull bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", ipswUserAgent)
	if offset > 0 && savedETag != "" {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		req.Header.Set("If-Range", savedETag)
	}

	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	respETag := strings.TrimSpace(resp.Header.Get("ETag"))
	var f *os.File
	var total int64
	switch resp.StatusCode {
	case http.StatusRequestedRangeNotSatisfiable:
		if offset > 0 && respETag == savedETag && strings.TrimSpace(resp.Header.Get("Content-Range")) == "bytes */"+strconv.FormatInt(offset, 10) {
			return false, nil
		}
		if offset > 0 {
			return true, nil
		}
		return false, fmt.Errorf("Apple restore download HTTP %d", resp.StatusCode)
	case http.StatusPartialContent:
		if offset == 0 {
			return false, errors.New("unexpected HTTP 206 without range request")
		}
		first, last, rangeTotal, ok := downloader.ContentRange(resp)
		if !ok || first != offset || last != rangeTotal-1 || resp.ContentLength <= 0 || offset+resp.ContentLength != rangeTotal || respETag != savedETag {
			return true, nil
		}
		total = rangeTotal
		f, err = os.OpenFile(partPath, os.O_WRONLY|os.O_APPEND, 0o600)
	case http.StatusOK:
		offset = 0
		total = max(resp.ContentLength, expectedSize)
		discardIPSWPartial(partPath)
		if isStrongETag(respETag) {
			if err := atomicfile.Write(etagPath, []byte(respETag), 0o600); err != nil {
				return false, err
			}
		}
		f, err = os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	default:
		return false, fmt.Errorf("Apple restore download HTTP %d", resp.StatusCode)
	}
	if err != nil {
		return false, err
	}
	defer f.Close()

	if total > maxRestoreBytes {
		return false, errors.New("Apple restore image exceeds the download size limit")
	}

	buf := make([]byte, 256<<10)
	done := offset
	lastReport := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if done+int64(n) > maxRestoreBytes {
				return false, errors.New("Apple restore image exceeded maximum allowed size")
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return false, werr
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
			return false, readErr
		}
	}
	return false, f.Sync()
}

func verifyIPSWFile(ctx context.Context, filePath string, r Release) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return err
	}
	if r.Size > 0 && info.Size() != r.Size {
		return fmt.Errorf("IPSW size %d does not match expected %d bytes", info.Size(), r.Size)
	}
	switch {
	case isHexDigest(r.Digest, 64):
		got, err := fileHashCtx(ctx, filePath, sha256.New())
		if err != nil {
			return err
		}
		if !strings.EqualFold(got, r.Digest) {
			return fmt.Errorf("IPSW SHA-256 %s does not match expected %s", got, r.Digest)
		}
	case isHexDigest(r.Digest, 40):
		got, err := fileHashCtx(ctx, filePath, sha1.New())
		if err != nil {
			return err
		}
		if !strings.EqualFold(got, r.Digest) {
			return fmt.Errorf("IPSW SHA-1 %s does not match expected %s", got, r.Digest)
		}
	default:
		return errors.New("IPSW release is missing a verified SHA-1 or SHA-256 digest")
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

func fileHashCtx(ctx context.Context, filePath string, h hash.Hash) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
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
