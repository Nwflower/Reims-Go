package guestlink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/guesttools"
)

const MaxHostDropFileBytes int64 = 2 << 30
const MaxHostDropTotalBytes int64 = 4 << 30

const MaxHostDropFolderFiles = 256

// CopyFileAtomic copies picked into sharedDir via a temporary file and
// publishes it under a unique filename without overwriting existing files.
func CopyFileAtomic(sharedDir, picked string) (string, error) {
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		return "", err
	}
	src, err := os.Open(picked)
	if err != nil {
		return "", err
	}
	defer src.Close()
	mode := os.FileMode(0o644)
	if st, err := src.Stat(); err == nil {
		mode |= st.Mode().Perm() & 0o111
	}
	base := filepath.Base(picked)
	tmp, err := os.CreateTemp(sharedDir, ".reims-deliver-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return "", err
	}
	_ = tmp.Chmod(mode)
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return AllocUniqueDropName(base, true, func(candidate string) (bool, error) {
		err := publishNoReplace(os.Link, tmpName, filepath.Join(sharedDir, candidate))
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return err == nil, err
	})
}

// publishNoReplace moves a completed temporary file to dst without replacing an
// existing entry. File systems without hard links (exFAT, some network shares)
// reserve the name exclusively and then rename over the reservation.
func publishNoReplace(link func(string, string) error, tmp, dst string) error {
	err := link(tmp, dst)
	if err == nil || errors.Is(err, os.ErrExist) {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = f.Close()
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

func DropSegment(s string) bool {
	return filepath.IsLocal(s) && !strings.HasPrefix(s, ".") &&
		!strings.ContainsAny(s, "/\\\x00:\u003c\u003e|\"?*\r\n")
}

var ErrDropSize = errors.New("host drop size limit exceeded")

func AllocUniqueDropName(base string, splitExt bool, claim func(string) (bool, error)) (string, error) {
	var ext string
	if splitExt {
		ext = filepath.Ext(base)
	}
	stem := strings.TrimSuffix(base, ext)
	candidate := base
	for n := 1; ; n++ {
		claimed, err := claim(candidate)
		if err != nil {
			return "", err
		}
		if claimed {
			return candidate, nil
		}
		candidate = fmt.Sprintf("%s (%d)%s", stem, n, ext)
	}
}

type Delivery struct {
	Ctx     context.Context
	Lock    *sync.Mutex
	Publish func(func() error) error
}

type cancelReader struct {
	ctx context.Context
	src io.Reader
}

func (r cancelReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

func (n *Delivery) allocUniqueDir(parent, base string) (string, error) {
	n.Lock.Lock()
	defer n.Lock.Unlock()
	return AllocUniqueDropName(base, false, func(candidate string) (bool, error) {
		err := n.Publish(func() error { return os.Mkdir(filepath.Join(parent, candidate), 0o755) })
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return err == nil, err
	})
}

func (n *Delivery) StageFolder(shared, src string, count int, limit int64) (string, []string, int64, error) {
	type entry struct {
		rel string
		st  os.FileInfo
	}
	var files []entry
	var estimated int64
	var walk func(string, int) error
	walk = func(rel string, depth int) error {
		dir := filepath.Join(src, rel)
		children, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := n.Ctx.Err(); err != nil {
				return err
			}
			if len(files) == count {
				break
			}
			if !DropSegment(child.Name()) {
				continue
			}
			next := filepath.Join(rel, child.Name())
			st, err := os.Lstat(filepath.Join(src, next))
			if err != nil {
				return err
			}
			if guesttools.IsDropSymlink(st) {
				continue
			}
			if st.IsDir() && depth < guesttools.MaxSharedDepth {
				if err := walk(next, depth+1); err != nil {
					return err
				}
			}
			if st.Mode().IsRegular() && st.Size() <= min(MaxHostDropFileBytes, limit-estimated) {
				files = append(files, entry{next, st})
				estimated += st.Size()
			}
		}
		return nil
	}
	if err := walk("", 2); err != nil || len(files) == 0 {
		return "", nil, 0, err
	}
	if err := os.MkdirAll(shared, 0o755); err != nil {
		return "", nil, 0, err
	}
	folder, err := n.allocUniqueDir(shared, filepath.Base(src))
	if err != nil {
		return "", nil, 0, err
	}
	dest := filepath.Join(shared, folder)
	var items []string
	var total int64
	for _, f := range files {
		parent := filepath.Dir(filepath.Join(dest, f.rel))
		base, size, err := n.DeliverFile(parent, filepath.Join(src, f.rel), f.st, min(MaxHostDropFileBytes, limit-total))
		if err != nil {
			return "", nil, 0, errors.Join(err, os.RemoveAll(dest))
		}
		items = append(items, filepath.ToSlash(filepath.Join(folder, filepath.Dir(f.rel), base)))
		total += size
	}
	return folder, items, total, nil
}

func (n *Delivery) DeliverFile(dir, path string, expected os.FileInfo, limit int64) (string, int64, error) {
	if err := n.Ctx.Err(); err != nil {
		return "", 0, err
	}
	if expected.Size() > limit {
		return "", 0, ErrDropSize
	}
	src, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return "", 0, err
	}
	if !st.Mode().IsRegular() || !os.SameFile(expected, st) {
		return "", 0, fmt.Errorf("%w: source changed", guesttools.ErrInvalidHostDrop)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(dir, ".reims-deliver-*")
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp.Name())
	size, copyErr := io.Copy(tmp, io.LimitReader(cancelReader{n.Ctx, src}, limit+1))
	closeErr := tmp.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", 0, err
	}
	if size > limit {
		return "", 0, ErrDropSize
	}
	base, err := n.deliverHostFileUnique(dir, filepath.Base(path), tmp.Name())
	return base, size, err
}

// Link publishes the completed file atomically and fails if another writer
// already owns the name, including writers outside this process.
func (n *Delivery) deliverHostFileUnique(dir, base, tmp string) (string, error) {
	n.Lock.Lock()
	defer n.Lock.Unlock()
	return AllocUniqueDropName(base, true, func(candidate string) (bool, error) {
		err := n.Publish(func() error { return publishNoReplace(os.Link, tmp, filepath.Join(dir, candidate)) })
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return err == nil, err
	})
}
