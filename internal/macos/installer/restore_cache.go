package installer

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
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
const maxRestoreBytes int64 = 64 << 30

// RestoreDir keeps native images separate from reims-ctl installers.
func RestoreDir(cfg *config.Config) string { return filepath.Join(cfg.ImagesDir(), "apple-restore") }

// RestoreCache manages downloaded Apple IPSW restore images.
type RestoreCache struct{ Dir string }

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
	release, err := lockRestoreCache(ctx, dir)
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

func restoreHTTPClient() *http.Client {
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

func lockRestoreCache(ctx context.Context, dir string) (func(), error) {
	lock := filepath.Join(dir, ".restore.lock")
	if info, err := os.Lstat(lock); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("restore image cache lock is not a regular file")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return filelock.Acquire(ctx, lock, 200*time.Millisecond)
}

func (c RestoreCache) withLockedDownload(
	ctx context.Context,
	onUpdate func(Update),
	fn func(dir string, onUpdate func(Update)) (*Result, error),
) (*Result, error) {
	dir, err := c.cacheDir(true)
	if err != nil {
		return nil, err
	}
	if onUpdate == nil {
		onUpdate = func(Update) {}
	}
	onUpdate(Update{Kind: KindNote, Message: WaitingNote})
	release, err := lockRestoreCache(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer release()
	return fn(dir, onUpdate)
}

type restoreHeaders struct {
	size   int64
	digest string
}

func isHexDigest(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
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
	if digest := resp.Header.Get("x-amz-meta-digest-sha256"); isHexDigest(digest, 64) {
		meta.digest = strings.ToLower(digest)
	}
	return meta, nil
}
