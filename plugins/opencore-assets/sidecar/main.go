// Command opencore-assets is the L3 Sidecar of the "OpenCore Assets" plugin.
//
// It keeps <data>/cache/reims-util supplied with the two packages reims-util
// downloads from GitHub while it builds a macOS VM's OpenCore image: the
// OpenCore 1.0.8 release and the OcBinaryData archive of a pinned commit. Both
// are identified by the same SHA-256 digests the host's built-in pre-fetch uses,
// so a package placed here is exactly the file reims-util would have fetched.
//
// The plugin offers three commands to its own view: status, prepare (download,
// retrying through GitHub mirrors) and import (a local package the user has).
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// asset is one package reims-util caches under $XDG_CACHE_HOME/reims-util.
// Name, URL and SHA-256 match reims-util 7867384 src/opencore/mod.rs.
type asset struct {
	Name string
	URL  string
	SHA  string
}

var pinnedAssets = []asset{
	{
		Name: "OpenCore-1.0.8-RELEASE.zip",
		URL:  "https://github.com/acidanthera/OpenCorePkg/releases/download/1.0.8/OpenCore-1.0.8-RELEASE.zip",
		SHA:  "2011e8b7216ecb2645d97ea710df965947edd406846e92050b9bc4190be6d27b",
	},
	{
		Name: "OcBinaryData-32500d5e3313f11cad00351ba1c6f9a4aa6cb0f7.zip",
		URL:  "https://github.com/acidanthera/OcBinaryData/archive/32500d5e3313f11cad00351ba1c6f9a4aa6cb0f7.zip",
		SHA:  "1ced15b42352a3a6c1b76ca95951f337fa79899acfb4ed80f329191716623741",
	},
}

// mirrorPrefixes wrap a full GitHub URL when a direct download fails.
var mirrorPrefixes = []string{
	"https://gh-proxy.org/",
	"https://ghfast.top/",
	"https://gh-proxy.com/",
}

// job is the single background download this plugin allows at a time.
type jobState struct {
	mu      sync.Mutex
	busy    bool
	message string
	lastErr string
}

var job jobState

func (p *jobState) begin(message string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy {
		return false
	}
	p.busy = true
	p.message = message
	p.lastErr = ""
	return true
}

func (p *jobState) update(message string) {
	p.mu.Lock()
	p.message = message
	p.mu.Unlock()
}

func (p *jobState) finish(err error) {
	p.mu.Lock()
	p.busy = false
	if err != nil {
		p.lastErr = err.Error()
	}
	p.message = ""
	p.mu.Unlock()
}

func (p *jobState) snapshot() (busy bool, message, lastErr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy, p.message, p.lastErr
}

// commandInvoke is the params payload of the host's `command/invoke` call.
type commandInvoke struct {
	Command string         `json:"command"`
	Args    map[string]any `json:"args"`
}

func (c commandInvoke) boolArg(key string, fallback bool) bool {
	if v, ok := c.Args[key].(bool); ok {
		return v
	}
	return fallback
}

func (c commandInvoke) stringArg(key string) string {
	if v, ok := c.Args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// cacheDirFor returns the reims-util cache directory inside the host data root.
func cacheDirFor(dataRoot string) string {
	return filepath.Join(dataRoot, "cache", "reims-util")
}

// dataRootFromPluginData climbs from the plugin's private data directory
// (<data>/plugins/data/<id>) to the host data root that holds `cache` and
// `plugins`.
func dataRootFromPluginData(pluginDataDir string) (string, error) {
	dir := strings.TrimSpace(pluginDataDir)
	if dir == "" {
		return "", errors.New("the host did not report a plugin data directory")
	}
	current := filepath.Clean(dir)
	for depth := 0; depth < 6; depth++ {
		if filepath.Base(current) == "plugins" {
			root := filepath.Dir(current)
			if root != "" && root != current {
				return root, nil
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return "", fmt.Errorf("cannot locate the data root above %s", dir)
}

// fileSHA256 returns the lowercase hex SHA-256 of path.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// present reports whether the cache already holds a with its pinned digest.
func present(cacheDir string, a asset) bool {
	sum, err := fileSHA256(filepath.Join(cacheDir, a.Name))
	return err == nil && strings.EqualFold(sum, a.SHA)
}

func missingNames(cacheDir string) []string {
	missing := make([]string, 0, len(pinnedAssets))
	for _, a := range pinnedAssets {
		if !present(cacheDir, a) {
			missing = append(missing, a.Name)
		}
	}
	return missing
}

// download fetches one asset, trying the direct URL first and then the mirror
// wrappers. Every attempt is verified against the pinned digest before it is
// renamed into place.
func download(ctx context.Context, cacheDir string, a asset, allowMirror bool) error {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	if present(cacheDir, a) {
		return nil
	}
	dest := filepath.Join(cacheDir, a.Name)
	urls := []string{a.URL}
	if allowMirror {
		for _, prefix := range mirrorPrefixes {
			urls = append(urls, prefix+a.URL)
		}
	}
	var failures []string
	for _, rawURL := range urls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := downloadOnce(ctx, rawURL, a, dest)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		failures = append(failures, fmt.Sprintf("%s: %v", rawURL, err))
	}
	return fmt.Errorf("下载 %s 失败：%s", a.Name, strings.Join(failures, "; "))
}

func downloadOnce(ctx context.Context, rawURL string, a asset, dest string) error {
	host := rawURL
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "reims-go-plugin-opencore-assets")
	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	part := dest + ".part"
	out, err := os.Create(part)
	if err != nil {
		return err
	}
	h := sha256.New()
	total := resp.ContentLength
	buf := make([]byte, 256*1024)
	var done int64
	lastReport := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			out.Close()
			_ = os.Remove(part)
			return err
		}
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				out.Close()
				_ = os.Remove(part)
				return err
			}
			_, _ = h.Write(buf[:n])
			done += int64(n)
			if time.Since(lastReport) >= time.Second {
				lastReport = time.Now()
				if total > 0 {
					job.update(fmt.Sprintf("%s · %s %d%%", a.Name, host, done*100/total))
				} else {
					job.update(fmt.Sprintf("%s · %s %d MB", a.Name, host, done>>20))
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			out.Close()
			_ = os.Remove(part)
			return readErr
		}
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(part)
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, a.SHA) {
		_ = os.Remove(part)
		return fmt.Errorf("SHA-256 不符：得到 %s，应为 %s", got, a.SHA)
	}
	_ = os.Remove(dest)
	if err := os.Rename(part, dest); err != nil {
		_ = os.Remove(part)
		return err
	}
	return nil
}

// prepare downloads every missing pinned asset in the background.
func prepare(cacheDir string, allowMirror bool) error {
	if !job.begin("准备下载 OpenCore 资源…") {
		return errors.New("已有下载任务在进行")
	}
	go func() {
		var err error
		for _, a := range pinnedAssets {
			if present(cacheDir, a) {
				continue
			}
			job.update("下载 " + a.Name)
			if err = download(context.Background(), cacheDir, a, allowMirror); err != nil {
				break
			}
		}
		job.finish(err)
	}()
	return nil
}

// importAsset copies a user-picked package into the cache after matching it
// against the pinned digests.
func importAsset(cacheDir, srcPath string) (string, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return "", errors.New("没有选择文件")
	}
	got, err := fileSHA256(srcPath)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(pinnedAssets))
	for _, a := range pinnedAssets {
		names = append(names, a.Name)
		if !strings.EqualFold(got, a.SHA) {
			continue
		}
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			return "", err
		}
		if present(cacheDir, a) {
			return a.Name, nil
		}
		src, err := os.Open(srcPath)
		if err != nil {
			return "", err
		}
		defer src.Close()
		dest := filepath.Join(cacheDir, a.Name)
		part := dest + ".part"
		out, err := os.Create(part)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(out, src); err != nil {
			out.Close()
			_ = os.Remove(part)
			return "", err
		}
		if err := out.Close(); err != nil {
			_ = os.Remove(part)
			return "", err
		}
		_ = os.Remove(dest)
		if err := os.Rename(part, dest); err != nil {
			_ = os.Remove(part)
			return "", err
		}
		return a.Name, nil
	}
	return "", fmt.Errorf("%s 不是固定的 OpenCore 资源包（%s）", filepath.Base(srcPath), strings.Join(names, ", "))
}

type packageStatus struct {
	Name    string `json:"name"`
	Present bool   `json:"present"`
	SHA256  string `json:"sha256"`
}

// statusPayload is what the view renders.
type statusPayload struct {
	Ready    bool            `json:"ready"`
	Missing  []string        `json:"missing"`
	CacheDir string          `json:"cache_dir"`
	Busy     bool            `json:"busy"`
	Message  string          `json:"message,omitempty"`
	LastErr  string          `json:"last_error,omitempty"`
	Packages []packageStatus `json:"packages"`
}

func statusFor(cacheDir string) statusPayload {
	busy, message, lastErr := job.snapshot()
	out := statusPayload{
		Ready:    !busy && len(missingNames(cacheDir)) == 0,
		Missing:  missingNames(cacheDir),
		CacheDir: cacheDir,
		Busy:     busy,
		Message:  message,
		LastErr:  lastErr,
	}
	for _, a := range pinnedAssets {
		out.Packages = append(out.Packages, packageStatus{Name: a.Name, Present: present(cacheDir, a), SHA256: a.SHA})
	}
	return out
}

func main() {
	srv := pluginsdk.New()
	var (
		once    sync.Once
		root    string
		rootErr error
	)
	cacheDir := func() (string, error) {
		once.Do(func() {
			root, rootErr = dataRootFromPluginData(srv.InitInfo().DataDir)
		})
		if rootErr != nil {
			return "", rootErr
		}
		return cacheDirFor(root), nil
	}

	srv.Handle("command/invoke", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var call commandInvoke
		if err := json.Unmarshal(raw, &call); err != nil {
			return nil, err
		}
		dir, err := cacheDir()
		if err != nil {
			return nil, err
		}
		switch strings.TrimSpace(call.Command) {
		case "status":
			return statusFor(dir), nil
		case "prepare":
			if err := prepare(dir, call.boolArg("allow_mirror", true)); err != nil {
				return nil, err
			}
			return statusFor(dir), nil
		case "import":
			path := call.stringArg("path")
			if path == "" {
				path, err = pickZipFile("选择 OpenCore 资源包")
				if err != nil {
					return nil, err
				}
				if path == "" {
					return map[string]any{"canceled": true}, nil
				}
			}
			name, err := importAsset(dir, path)
			if err != nil {
				return nil, err
			}
			return map[string]any{"imported": name, "status": statusFor(dir)}, nil
		default:
			return nil, fmt.Errorf("unknown command %q", call.Command)
		}
	})

	if err := srv.Serve(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "opencore-assets sidecar:", err)
		os.Exit(1)
	}
}
