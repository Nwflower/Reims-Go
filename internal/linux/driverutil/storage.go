package driverutil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func DriverID(id string, resolve func() string, fallback string) string {
	if value := strings.TrimSpace(id); value != "" {
		return value
	}
	if resolve != nil {
		if value := strings.TrimSpace(resolve()); value != "" {
			return value
		}
	}
	return fallback
}

func DataRoot(resolve func() string) string {
	if resolve == nil {
		return ""
	}
	return strings.TrimSpace(resolve())
}

func VMRoot(root, subdir string) string {
	if root = strings.TrimSpace(root); root == "" {
		return ""
	}
	return filepath.Join(root, filepath.FromSlash(subdir))
}

type VMLocks struct{ locks sync.Map }

func (l *VMLocks) Lock(name string) func() {
	value, _ := l.locks.LoadOrStore(strings.ToLower(strings.TrimSpace(name)), new(sync.Mutex))
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func Owned(dir string, id func() string) bool {
	if _, err := os.Stat(filepath.Join(dir, driver.OwnerMarkerFile)); err != nil {
		return false
	}
	return driver.ReadOwnerDriver(dir) == id()
}

// OwnedDirs enumerates immediate children only, skipping links and foreign VMs.
func OwnedDirs(root string, owned func(string) bool) ([]string, error) {
	if root == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if owned(dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

func Inventory[T any](root string, owned func(string) bool, read func(string, string) (T, error), info func(T, string) driver.VMInfo) ([]driver.VMInfo, error) {
	dirs, err := OwnedDirs(root, owned)
	if err != nil {
		return nil, err
	}
	var out []driver.VMInfo
	for _, dir := range dirs {
		if cfg, err := read(dir, filepath.Base(dir)); err == nil {
			out = append(out, info(cfg, dir))
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out, nil
}

// FindVM prefers an exact record name over the first case-insensitive alias.
func FindVM[T any](root string, owned func(string) bool, name, label string, read func(string, string) (T, error), nameOf func(T) string) (T, string, error) {
	var fallback T
	var match string
	target := strings.TrimSpace(name)
	if target == "" {
		return fallback, "", errors.New("VM name is required")
	}
	dirs, _ := OwnedDirs(root, owned)
	for _, dir := range dirs {
		base := filepath.Base(dir)
		cfg, err := read(dir, base)
		if err != nil {
			continue
		}
		n := nameOf(cfg)
		if n == target {
			return cfg, dir, nil
		}
		if match == "" && (strings.EqualFold(n, target) || strings.EqualFold(base, target)) {
			fallback, match = cfg, dir
		}
	}
	if match != "" {
		return fallback, match, nil
	}
	return fallback, "", fmt.Errorf("%s VM %q not found", label, name)
}

func Show[T any](ctx context.Context, name string, find func(string) (T, string, error), info func(T, string) driver.VMInfo) (driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return driver.VMInfo{}, err
	}
	cfg, dir, err := find(name)
	if err != nil {
		return driver.VMInfo{}, err
	}
	return info(cfg, dir), nil
}

func WithinRoot(path, root string) bool {
	absRoot, err1 := filepath.Abs(strings.TrimSpace(root))
	absPath, err2 := filepath.Abs(strings.TrimSpace(path))
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(strings.ToLower(absRoot), strings.ToLower(absPath))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// DeleteVM anchors deletion under the data root and rechecks identity after shutdown.
func DeleteVM(dataRoot, subdir, vmDir, configFile string, owned func(string) bool, keepFiles bool, stop func() error) error {
	root := VMRoot(dataRoot, subdir)
	rel, err := filepath.Rel(root, vmDir)
	if root == "" || err != nil || !filepath.IsLocal(rel) || rel == "." || filepath.Base(rel) != rel {
		return fmt.Errorf("refusing to delete VM directory %q outside %q", vmDir, root)
	}
	data, err := os.OpenRoot(dataRoot)
	if err != nil {
		return err
	}
	defer data.Close()
	// Even a relative link to another directory inside DataRoot must not
	// turn that directory into the deletion root.
	for _, component := range []string{"vms", filepath.FromSlash(subdir)} {
		if info, err := data.Lstat(component); err != nil || !info.IsDir() {
			return fmt.Errorf("refusing to delete through unverified VM root %q", root)
		}
	}
	vms, err := data.OpenRoot(filepath.FromSlash(subdir))
	if err != nil {
		return err
	}
	defer vms.Close()
	dir := filepath.Base(vmDir)
	before, err := vms.Lstat(dir)
	if err != nil || !before.IsDir() {
		return fmt.Errorf("cannot verify VM directory %q", vmDir)
	}
	if err := stop(); err != nil {
		return err
	}
	if current, err := vms.Lstat(dir); err != nil || !os.SameFile(before, current) || !owned(vmDir) {
		return fmt.Errorf("VM directory %q changed during shutdown", vmDir)
	}
	if !keepFiles {
		return vms.RemoveAll(dir)
	}
	for _, file := range []string{configFile, driver.OwnerMarkerFile} {
		if err := vms.Remove(filepath.Join(dir, file)); err != nil {
			return err
		}
	}
	return nil
}

func ReadLogs[T any](ctx context.Context, name, file string, find func(string) (T, string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	_, dir, err := find(name)
	if err != nil {
		return "", err
	}
	f, err := os.Open(filepath.Join(dir, file))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("invalid VM log")
	}
	return readLogTail(f, st.Size())
}

const (
	maxLogBytes = 4 << 20
	// Leave room for the result object, JSON-RPC envelope and request ID.
	maxEncodedLogBytes = pluginproto.MaxRPCFrameBytes - (64 << 10)
	logTruncated       = "[log truncated: showing tail]\n"
)

func readLogTail(f io.ReaderAt, size int64) (string, error) {
	data := make([]byte, min(size, maxLogBytes))
	offset := size - int64(len(data))
	n, err := f.ReadAt(data, offset)
	if err != nil && err != io.EOF {
		return "", err
	}
	data = data[:n]
	start := logJSONStart(data)
	if start == 0 && offset == 0 {
		return string(data), nil
	}

	// Keep the notice inside the byte limit. Skip a partial first line,
	// but retain the suffix of a single oversized line, even without LF.
	start = max(start, len(data)+len(logTruncated)-maxLogBytes)
	for start < len(data) && !utf8.RuneStart(data[start]) {
		start++
	}
	if start == 0 || data[start-1] != '\n' {
		if i := bytes.IndexByte(data[start:], '\n'); i >= 0 && start+i+1 < len(data) {
			start += i + 1
		}
	}
	return logTruncated + string(data[start:]), nil
}

// JSON may expand a control byte or malformed UTF-8 byte to six bytes.
// Budget the escaped suffix without allocating another multi-MiB buffer.
func logJSONStart(data []byte) int {
	// Two quotes and one extra byte for the notice's escaped newline.
	budget := maxEncodedLogBytes - len(logTruncated) - 3
	for end := len(data); end*6 > budget; {
		r, n := utf8.DecodeLastRune(data[:end])
		switch r {
		case '\n', '\r', '\t', '\b', '\f', '"', '\\':
			budget -= 2
		case '<', '>', '&', '\u2028', '\u2029':
			budget -= 6
		default:
			if r < 0x20 || (r == utf8.RuneError && n == 1) {
				budget -= 6
			} else {
				budget -= n
			}
		}
		if budget < 0 {
			return end
		}
		end -= n
	}
	return 0
}

func OpenLog(path string, stderr io.Writer) (io.Writer, io.Closer) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return stderr, nil
	}
	if stderr != nil {
		return io.MultiWriter(f, stderr), f
	}
	return f, f
}

func SnapshotKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:8])
}

func SortSnapshots(out []driver.DiskSnapshot) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].Name < out[j].Name
	})
}
