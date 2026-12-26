// Package rootfs confines Guest Tools host file sharing and WebDAV access
// within verified OS filesystem roots, rejecting symlinks, junctions, and
// post-registration path redirections.
package rootfs

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/net/webdav"
)

// NormalizeDriveLetter accepts C, C:, or C:\ and returns the canonical letter C.
func NormalizeDriveLetter(raw string) (string, bool) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.TrimSuffix(s, `\`)
	s = strings.TrimSuffix(s, ":")
	if len(s) != 1 || s[0] < 'A' || s[0] > 'Z' {
		return "", false
	}
	return s, true
}

// RootWebDAVFS implements webdav.FileSystem confined to a single host root.
type RootWebDAVFS struct {
	Root       SharedRoot
	ReadOnly   bool
	CreateRoot bool
	Verify     func() error
	VerifyRoot func(*os.Root) error
	AccessMu   *sync.RWMutex
}

// NewRootWebDAVFS creates and probes a root-confined WebDAV filesystem.
func NewRootWebDAVFS(root SharedRoot, readOnly, createRoot bool, verify func() error) (*RootWebDAVFS, error) {
	f := &RootWebDAVFS{Root: root, ReadOnly: readOnly, CreateRoot: createRoot, Verify: verify}
	if err := f.Probe(); err != nil {
		return nil, err
	}
	return f, nil
}

// Probe verifies that the underlying root is valid and accessible.
func (f *RootWebDAVFS) Probe() error {
	if f.Root.Path == "" && f.Root.Err == nil {
		return os.ErrInvalid
	}
	r, _, err := f.open("/", false)
	if err != nil {
		return err
	}
	return r.Close()
}

// SharedRoot records a configured share directory along with its canonical path
// captured at registration time to detect symlink/junction redirection.
type SharedRoot struct {
	Path      string
	Canonical string
	Err       error
}

// ConfigureSharedRoot resolves and validates a share root path before use.
func ConfigureSharedRoot(name string) SharedRoot {
	abs, err := filepath.Abs(name)
	if err != nil {
		return SharedRoot{Err: err}
	}
	canonical, err := canonicalSharedPath(abs)
	if err != nil {
		return SharedRoot{Err: err}
	}
	// Normalize existing parent aliases such as /var, but reject a link at
	// the share directory itself.
	if parent := filepath.Dir(abs); parent != abs {
		r, err := os.OpenRoot(parent)
		if err == nil {
			_, err = StatDAVEntry(r, filepath.Base(abs))
			r.Close()
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return SharedRoot{Err: err}
		}
	}
	return SharedRoot{Path: abs, Canonical: canonical}
}

// Resolve the existing portion of a path before the share has been created.
func canonicalSharedPath(name string) (string, error) {
	resolved, err := canonicalExistingPath(name)
	parent := filepath.Dir(name)
	if !errors.Is(err, os.ErrNotExist) || parent == name {
		return resolved, err
	}
	resolved, err = canonicalSharedPath(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolved, filepath.Base(name)), nil
}

// OpenSharedRoot opens root with os.OpenRoot (optionally creating it first)
// and verifies it has not been redirected away from its canonical path.
func OpenSharedRoot(root SharedRoot, createRoot bool) (*os.Root, error) {
	if root.Err != nil {
		return nil, root.Err
	}
	r, err := os.OpenRoot(root.Path)
	if errors.Is(err, os.ErrNotExist) && createRoot {
		resolved, resolveErr := canonicalSharedPath(root.Path)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if resolved != root.Canonical {
			return nil, os.ErrPermission
		}
		if err := os.MkdirAll(root.Canonical, 0o755); err != nil {
			return nil, err
		}
		r, err = os.OpenRoot(root.Path)
	}
	if err != nil || root.Canonical == "" {
		return r, err
	}
	return verifySharedRoot(r, root.Canonical)
}

func verifySharedRoot(root *os.Root, canonical string) (*os.Root, error) {
	if err := CheckSharedRootPath(root, canonical); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

// DAVRelativePath cleans and validates a slash-separated relative WebDAV path.
func DAVRelativePath(name string) (string, error) {
	if strings.ContainsAny(name, "\x00\\") {
		return "", os.ErrInvalid
	}
	clean := path.Clean("/" + name)
	if clean == "/" {
		return ".", nil
	}
	return strings.TrimPrefix(clean, "/"), nil
}

func (f *RootWebDAVFS) open(name string, write bool) (*os.Root, string, error) {
	if f.Verify != nil {
		if err := f.Verify(); err != nil {
			return nil, "", err
		}
	}
	if write && f.ReadOnly {
		return nil, "", os.ErrPermission
	}
	name, err := DAVRelativePath(name)
	if err != nil {
		return nil, "", err
	}
	if write && name == "." {
		return nil, "", os.ErrPermission
	}
	r, err := OpenSharedRoot(f.Root, f.CreateRoot)
	if err != nil {
		return nil, "", err
	}
	if f.VerifyRoot != nil {
		if err := f.VerifyRoot(r); err != nil {
			r.Close()
			return nil, "", err
		}
	}
	return r, name, nil
}

func (f *RootWebDAVFS) Mkdir(_ context.Context, name string, perm os.FileMode) error {
	if f.AccessMu != nil {
		f.AccessMu.RLock()
		defer f.AccessMu.RUnlock()
	}
	r, name, err := f.open(name, true)
	if err != nil {
		return err
	}
	defer r.Close()
	return r.Mkdir(name, perm)
}

func (f *RootWebDAVFS) OpenFile(_ context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	const writeFlags = os.O_WRONLY | os.O_RDWR | os.O_APPEND | os.O_CREATE | os.O_EXCL | os.O_TRUNC
	write := flag&writeFlags != 0
	if write && f.AccessMu != nil {
		f.AccessMu.RLock()
		defer f.AccessMu.RUnlock()
	}
	r, name, err := f.open(name, write)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if !f.ReadOnly {
		if _, err := StatDAVEntry(r, name); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	file, err := r.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	if write && f.AccessMu != nil {
		return &verifiedDAVFile{File: file, fs: f}, nil
	}
	return file, nil
}

type verifiedDAVFile struct {
	webdav.File
	fs *RootWebDAVFS
}

func (f *verifiedDAVFile) Write(p []byte) (int, error) {
	f.fs.AccessMu.RLock()
	defer f.fs.AccessMu.RUnlock()
	if err := f.fs.Verify(); err != nil {
		return 0, err
	}
	return f.File.Write(p)
}

func (f *RootWebDAVFS) RemoveAll(_ context.Context, name string) error {
	if f.AccessMu != nil {
		f.AccessMu.RLock()
		defer f.AccessMu.RUnlock()
	}
	r, name, err := f.open(name, true)
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := StatDAVEntry(r, name); err != nil && !os.IsNotExist(err) {
		return err
	}
	return r.RemoveAll(name)
}

func (f *RootWebDAVFS) Rename(_ context.Context, oldName, newName string) error {
	if f.AccessMu != nil {
		f.AccessMu.RLock()
		defer f.AccessMu.RUnlock()
	}
	r, oldName, err := f.open(oldName, true)
	if err != nil {
		return err
	}
	defer r.Close()
	newName, err = DAVRelativePath(newName)
	if err != nil {
		return err
	}
	if newName == "." {
		return os.ErrPermission
	}
	if _, err := StatDAVEntry(r, oldName); err != nil {
		return err
	}
	if _, err := StatDAVEntry(r, newName); err != nil && !os.IsNotExist(err) {
		return err
	}
	return r.Rename(oldName, newName)
}

func (f *RootWebDAVFS) Stat(_ context.Context, name string) (os.FileInfo, error) {
	r, name, err := f.open(name, false)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if f.ReadOnly {
		return r.Stat(name)
	}
	return StatDAVEntry(r, name)
}

// StatDAVEntry keeps symlinks out of recursive WebDAV copies and rejects
// name-surrogate reparse points (junctions) as entries.
func StatDAVEntry(r *os.Root, name string) (os.FileInfo, error) {
	info, err := r.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrPermission
	}
	if info.Mode()&os.ModeIrregular != 0 {
		if err := checkIrregularEntry(r, name); err != nil {
			return nil, err
		}
	}
	return info, nil
}

// CheckTransfer rejects WebDAV MOVE/COPY operations that alias the same file
// or descend into a filesystem alias of src/dst.
func (f *RootWebDAVFS) CheckTransfer(src, dst string) error {
	r, src, err := f.open(src, false)
	if err != nil {
		return err
	}
	defer r.Close()
	from, err := StatDAVEntry(r, src)
	if errors.Is(err, os.ErrNotExist) {
		return os.ErrNotExist
	}
	if err != nil {
		return err
	}
	to, err := StatDAVEntry(r, dst)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if to != nil && os.SameFile(from, to) {
		return os.ErrPermission
	}
	if err := rejectDAVPathIdentity(r, path.Dir(dst), from); err != nil {
		return err
	}
	if to == nil {
		return nil
	}
	return rejectDAVPathIdentity(r, path.Dir(src), to)
}

// The filesystem can recognize aliases that URL path comparison cannot.
func rejectDAVPathIdentity(r *os.Root, name string, entry os.FileInfo) error {
	for ; name != "."; name = path.Dir(name) {
		to, err := StatDAVEntry(r, name)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil && os.SameFile(entry, to) {
			return os.ErrPermission
		}
	}
	return nil
}
