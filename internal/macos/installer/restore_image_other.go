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
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

// RestoreKind is the installer task/cache kind for Apple Silicon guests.
const RestoreKind = "ipsw"

const maxRestoreBytesNonDarwin int64 = 64 << 30

// RestoreDir keeps native images separate from reims-ctl installers.
func RestoreDir(cfg *config.Config) string { return filepath.Join(cfg.ImagesDir(), "apple-restore") }

// LatestRestore fetches the newest supported VirtualMac2,1 macOS IPSW release.
func LatestRestore(ctx context.Context) (Release, error) {
	list, err := ListARM64RestoreReleases(ctx)
	if err != nil && len(list) == 0 {
		return Release{}, err
	}
	return PickARM64RestoreRelease(list, "latest")
}

type RestoreCache struct{ Dir string }

func (c RestoreCache) cacheDir(create bool) (string, error) {
	if !filepath.IsAbs(c.Dir) {
		return "", errors.New("restore images need an absolute data directory")
	}
	if create {
		if err := os.MkdirAll(c.Dir, 0o700); err != nil {
			return "", err
		}
	}
	info, err := os.Lstat(c.Dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("restore image cache is not a directory")
	}
	return c.Dir, nil
}

func lockRestoreCacheNonDarwin(ctx context.Context, dir string) (func(), error) {
	lock := filepath.Join(dir, ".restore.lock")
	if info, err := os.Lstat(lock); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("restore image cache lock is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return filelock.Acquire(ctx, lock, 200*time.Millisecond)
}

func (c RestoreCache) List() ([]Cached, error) {
	cacheDir, err := c.cacheDir(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil, err
	}
	var out []Cached
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		base, partial := strings.CutSuffix(name, ".part.ipsw")
		if partial {
			base += ".ipsw"
		}
		parts := ipswNamePattern.FindStringSubmatch(base)
		if parts == nil {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() <= 0 {
			continue
		}
		item := Cached{
			Name:    name,
			Kind:    RestoreKind,
			Partial: partial,
			Title:   "macOS " + parts[1],
			Version: parts[1],
			Build:   parts[2],
			Bytes:   info.Size(),
		}
		if !partial {
			item.Path = filepath.Join(cacheDir, name)
		}
		out = append(out, item)
	}
	return out, nil
}

func (c RestoreCache) Delete(ctx context.Context, name string) error {
	base, partial := strings.CutSuffix(name, ".part.ipsw")
	if partial {
		base += ".ipsw"
	}
	if !ipswNamePattern.MatchString(base) {
		return errors.New("not a cached restore image name")
	}
	dir, err := c.cacheDir(false)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	release, err := lockRestoreCacheNonDarwin(ctx, dir)
	if err != nil {
		return fmt.Errorf("restore image cache is busy: %w", err)
	}
	defer release()
	file := filepath.Join(dir, name)
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("restore image cache entry is not a regular file")
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	if partial {
		if err := os.Remove(file + ".etag"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func restoreHTTPClientNonDarwin() *http.Client {
	transport := netproxy.NewTransport()
	transport.DisableCompression = true
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || !isHTTPSAppleCDNURL(req.URL) || path.Base(req.URL.Path) != path.Base(via[0].URL.Path) {
				return errors.New("unexpected redirect while downloading Apple restore image")
			}
			return nil
		},
	}
}

func (c RestoreCache) Download(ctx context.Context, r Release, onUpdate func(Update)) (*Result, error) {
	name, err := validateIPSWReleaseURL(r, false)
	if err != nil {
		return nil, err
	}
	if r.Size > maxRestoreBytesNonDarwin {
		return nil, errors.New("Apple restore image exceeds the download size limit")
	}
	return c.download(ctx, r, name, restoreHTTPClientNonDarwin(), onUpdate)
}

func (c RestoreCache) download(ctx context.Context, r Release, name string, client *http.Client, onUpdate func(Update)) (*Result, error) {
	dir, err := c.cacheDir(true)
	if err != nil {
		return nil, err
	}
	if onUpdate == nil {
		onUpdate = func(Update) {}
	}
	onUpdate(Update{Kind: KindNote, Message: WaitingNote})
	release, err := lockRestoreCacheNonDarwin(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer release()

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

	if total > maxRestoreBytesNonDarwin {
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
			if done+int64(n) > maxRestoreBytesNonDarwin {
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
