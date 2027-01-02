// Package installer manages Apple recovery and offline media in the shared
// portable data root. The lock and filenames remain compatible with older clients.
package installer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/pelletier/go-toml/v2"
)

type Client struct {
	InstallersDir string
	registryDir   string
	LockPoll      time.Duration
	Downloader    func() downloader.Provider
	httpClient    *http.Client
}

func NewClient(cfg *config.Config) *Client {
	return &Client{InstallersDir: Dir(cfg), registryDir: registry.Dir(cfg.DataRoot), LockPoll: time.Second}
}

func Dir(cfg *config.Config) string { return filepath.Join(registry.DataDir(cfg), "installers") }

// Release is an InstallAssistant product in Apple's software update catalog.
type Release struct {
	Product      string `json:"product"`
	Title        string `json:"title"`   // "macOS Tahoe"
	Version      string `json:"version"` // "26.7.3"
	Build        string `json:"build"`   // "25G342"
	Posted       string `json:"posted"`  // "2026-11-16"
	Size         int64  `json:"size"`    // bytes of Apple's InstallAssistant.pkg
	URL          string `json:"url,omitempty"`
	IntegrityURL string `json:"integrity_url,omitempty"`
	Digest       string `json:"digest,omitempty"`
}

// Result is what a finished offline download made.
type Result struct {
	Image   string `json:"image"`
	Version string `json:"version"`
	Build   string `json:"build,omitempty"`
}

// Prepare resolves media for non-GUI creation with the same verification
// and lock as the standalone installer command.
func (c *Client) Prepare(ctx context.Context, version string, offline bool, log io.Writer) (string, error) {
	download := c.DownloadOnline
	if offline {
		download = c.DownloadOffline
	}
	result, err := download(ctx, version, func(u Update) {
		if log != nil && u.Message != "" {
			fmt.Fprintln(log, u.Message)
		}
	})
	if err != nil {
		return "", err
	}
	return result.Image, nil
}

// DownloadOffline makes the offline installer for version (a release such as
// "26.7.1", a build, a name such as "tahoe", or "latest") in the installers
// directory: it downloads it, continues a stopped download, or checks one
// already there. It waits for any other download holding the directory's lock.
func (c *Client) DownloadOffline(ctx context.Context, version string, onUpdate func(Update)) (*Result, error) {
	v := strings.TrimSpace(version)
	if v == "" || strings.EqualFold(v, "list") {
		return nil, errors.New("give the macOS release to download, such as 26.7.1, tahoe or latest")
	}
	return c.withDownloadLock(ctx, v, onUpdate, c.downloadOffline)
}

// DownloadOnline downloads Apple's ~1 GB online recovery image (BaseSystem.dmg)
func (c *Client) DownloadOnline(ctx context.Context, version string, onUpdate func(Update)) (*Result, error) {
	v := strings.TrimSpace(version)
	if v == "" {
		v = "latest"
	}
	if strings.EqualFold(v, "list") {
		return nil, errors.New("give the macOS release to download, such as tahoe, 26 or latest")
	}
	return c.withDownloadLock(ctx, v, onUpdate, c.downloadOnline)
}

func (c *Client) withDownloadLock(ctx context.Context, v string, onUpdate func(Update), download func(context.Context, string, func(Update)) (*Result, error)) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if onUpdate == nil {
		onUpdate = func(Update) {}
	}
	if err := os.MkdirAll(c.InstallersDir, 0o755); err != nil {
		return nil, err
	}
	unlock, err := c.lock(ctx, onUpdate)
	if err != nil {
		return nil, err
	}
	defer unlock()

	return download(ctx, v, onUpdate)
}

func (c *Client) transfer(ctx context.Context, req downloader.Request, step string, update func(Update)) error {
	update(Update{Kind: KindStep, Step: step, Message: step, Percent: -1})
	progress := func(p downloader.Progress) {
		update(Update{Kind: KindProgress, Step: step, Done: p.Done, Total: p.Total, Percent: percentOf(p.Done, p.Total)})
	}
	if st, err := os.Lstat(req.DestPath); err == nil && !st.Mode().IsRegular() {
		return errors.New("invalid partial download")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if c.Downloader != nil {
		if provider := c.Downloader(); provider != nil {
			err := provider.Download(ctx, req, progress)
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			update(Update{Kind: KindNote, Message: fmt.Sprintf("Downloader %s failed (%v), retrying with built-in HTTP", provider.ID(), err), Percent: -1})
		}
	}
	return downloader.NewParallelDownloader(func() downloader.ParallelOptions {
		return downloader.ParallelOptions{Connections: 1, ProxyMode: downloader.ProxyModeAuto}
	}).Download(ctx, req, progress)
}

// WaitingNote is reported once while another download holds the installers
// directory lock.
const WaitingNote = host.WaitingNote

const waitingNote = WaitingNote

func (c *Client) lock(ctx context.Context, onUpdate func(Update)) (func(), error) {
	path := filepath.Join(c.InstallersDir, ".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	poll := c.LockPoll
	if poll <= 0 {
		poll = time.Second
	}
	said := false
	for {
		ok, err := filelock.TryLock(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		if ok {
			return func() { filelock.Unlock(f); f.Close() }, nil
		}
		if !said {
			// Same wording as reims-ctl (reims_util.rs:587).
			onUpdate(Update{Kind: KindNote, Message: waitingNote, Percent: -1})
			said = true
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// Busy reports whether a download (here or in reims-ctl) holds the installers
// directory right now.
func (c *Client) Busy() bool {
	f, err := os.OpenFile(filepath.Join(c.InstallersDir, ".lock"), os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	ok, err := filelock.TryLock(f)
	if err != nil || !ok {
		return err == nil
	}
	filelock.Unlock(f)
	return false
}

// Cached is a file kept in the installers directory.
type Cached struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	Kind    string `json:"kind"` // offline | online | ipsw | other
	Partial bool   `json:"partial"`
	Title   string `json:"title,omitempty"`   // "macOS Tahoe"
	Version string `json:"version,omitempty"` // "26.6.2"
	Build   string `json:"build,omitempty"`   // "25G83"
}

// ListCached lists the files kept for new VMs, by name, skipping hidden files
// such as the lock (downloads.rs:43-70).
func (c *Client) ListCached() ([]Cached, error) {
	entries, err := os.ReadDir(c.InstallersDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Cached
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".reims-dl.json") || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		item := Describe(name)
		item.Path = filepath.Join(c.InstallersDir, name)
		item.Bytes = info.Size()
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Describe says what a kept file is from its name, as reims-ctl does
// (downloads.rs:72-97):
//
//	macOS-Tahoe-26.6.2-25G83-offline-installer.img
//	macOS-Tahoe-online-installer.dmg
//	UniversalMac_27.2.1_26B131_Restore.ipsw
//
// with ".part" for a download that stopped part way.
func Describe(name string) Cached {
	c := Cached{Name: name, Kind: "other"}
	base := name
	if b, ok := strings.CutSuffix(name, ".part"); ok {
		c.Partial = true
		base = b
	}
	if n, ok := strings.CutPrefix(base, "macOS-"); ok {
		if n, ok := strings.CutSuffix(n, "-offline-installer.img"); ok {
			parts := strings.Split(n, "-")
			if len(parts) >= 3 {
				c.Kind = "offline"
				c.Build = parts[len(parts)-1]
				c.Version = parts[len(parts)-2]
				c.Title = "macOS " + strings.Join(parts[:len(parts)-2], " ")
			}
			return c
		}
		if n, ok := strings.CutSuffix(n, "-online-installer.dmg"); ok {
			c.Kind = "online"
			c.Title = "macOS " + strings.ReplaceAll(n, "-", " ")
			return c
		}
	}
	if strings.HasPrefix(base, "UniversalMac_") && strings.HasSuffix(base, "_Restore.ipsw") {
		parts := strings.Split(base, "_")
		if len(parts) == 4 {
			c.Kind = "ipsw"
			c.Version = parts[1]
			c.Build = parts[2]
			c.Title = "macOS"
		}
	}
	return c
}

// DeleteCached takes the same exclusive lock as downloads. Refuse deletion
// when a registration or its media references cannot be inspected.
func (c *Client) DeleteCached(ctx context.Context, name string, stdout io.Writer) error {
	if !filepath.IsLocal(name) || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\:\x00") || strings.HasSuffix(name, ".reims-dl.json") || strings.TrimRight(name, " .") != name {
		return fmt.Errorf("not a download name: %q", name)
	}
	if c.registryDir == "" {
		return errors.New("no VM registry configured")
	}
	f, err := os.OpenFile(filepath.Join(c.InstallersDir, ".lock"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	ok, err := filelock.TryLock(f)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s is being downloaded", name)
	}
	defer filelock.Unlock(f)
	path := filepath.Join(c.InstallersDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("download is not a regular file")
	}
	vms, err := registry.Read(c.registryDir, os.ReadFile)
	if err != nil {
		return err
	}
	for _, vm := range vms {
		raw, err := os.ReadFile(filepath.Join(vm.Directory, "vm.toml"))
		if err != nil {
			return err
		}
		var media struct {
			Disk string `toml:"disk"`
			Q35  struct {
				Installer string `toml:"installer"`
				OpenCore  string `toml:"opencore"`
				Code      string `toml:"firmware_code"`
				Vars      string `toml:"firmware_vars"`
			} `toml:"q35"`
			VMApple struct {
				Aux string `toml:"aux"`
			} `toml:"vmapple"`
			ExtraArgs []string `toml:"extra_args"`
		}
		if err := toml.Unmarshal(raw, &media); err != nil {
			return err
		}
		for _, ref := range []string{media.Disk, media.Q35.Installer, media.Q35.OpenCore, media.Q35.Code, media.Q35.Vars, media.VMApple.Aux} {
			if ref == "" || host.IsWindowsRawDevicePath(ref) {
				continue
			}
			ref = config.ExpandHomePath(ref)
			if !filepath.IsAbs(ref) {
				ref = filepath.Join(vm.Directory, ref)
			}
			other, err := os.Stat(ref)
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if strings.EqualFold(filepath.Clean(ref), path) || err == nil && os.SameFile(info, other) {
				return fmt.Errorf("%s is in use by %s", name, vm.Name)
			}
		}
		for _, arg := range media.ExtraArgs {
			if strings.Contains(strings.ToLower(filepath.ToSlash(arg)), strings.ToLower(filepath.ToSlash(path))) {
				return fmt.Errorf("%s is in use by %s", name, vm.Name)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(c.InstallersDir, "."+name+".reims-dl.json"))
	_ = os.Remove(path + ".reims-dl.json")
	if stdout != nil {
		fmt.Fprintln(stdout, "Deleted", name)
	}
	return nil
}
