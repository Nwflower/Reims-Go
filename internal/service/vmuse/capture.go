package vmuse

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"time"
)

const captureSubdir = "vmuse-captures"

var captureName = regexp.MustCompile(`^shot-[A-Z2-7]{26,}\.frame$`)

type captureSweeper struct {
	active sync.Map
	sweep  func(*os.Root, time.Time)
}

var history = captureSweeper{sweep: sweepCaptures}

// Keep one job per directory through completion and a cooldown. Open a
// separate handle in the worker and discard a job if the directory rotated.
func (s *captureSweeper) schedule(base string, expected os.FileInfo) {
	if _, busy := s.active.LoadOrStore(base, true); busy {
		return
	}
	go func() {
		defer time.AfterFunc(time.Minute, func() { s.active.Delete(base) })
		root, err := os.OpenRoot(base)
		if err != nil {
			return
		}
		defer root.Close()
		if now, err := root.Stat("."); err == nil && os.SameFile(expected, now) {
			s.sweep(root, time.Now().Add(-time.Hour))
		}
	}()
}

// Keep raw pixels in a private directory. Never sweep the caller's temp
// directory or follow links into another directory when retrying removal.
func NewCapture(dir string) (string, func(bool), error) {
	return history.newCapture(dir)
}

func (s *captureSweeper) newCapture(dir string) (string, func(bool), error) {
	base := filepath.Join(dir, captureSubdir)
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", nil, err
	}
	info, err := os.Lstat(base)
	if err != nil {
		return "", nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", nil, errors.New("invalid capture directory")
	}
	if info.Mode().Perm()&0077 != 0 && runtime.GOOS != "windows" {
		return "", nil, errors.New("capture directory is not private")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	current, err := root.Stat(".")
	if err != nil || !os.SameFile(info, current) {
		return "", nil, errors.New("capture directory changed")
	}
	s.schedule(base, current)
	name := "shot-" + rand.Text() + ".frame"
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", nil, err
	}
	if err = f.Close(); err != nil {
		_ = root.Remove(name)
		return "", nil, err
	}
	remove := func() error {
		now, err := os.Lstat(base)
		if err != nil || !os.SameFile(current, now) {
			return os.ErrNotExist
		}
		r, err := os.OpenRoot(base)
		if err != nil {
			return err
		}
		defer r.Close()
		if actual, err := r.Stat("."); err != nil || !os.SameFile(current, actual) {
			return os.ErrNotExist
		}
		if st, e := r.Lstat(name); e == nil && st.Mode().IsRegular() {
			return r.Remove(name)
		} else {
			return e
		}
	}
	return filepath.Join(base, name), func(late bool) {
		err := remove()
		if late || err != nil && !errors.Is(err, os.ErrNotExist) {
			go retryRemoval(context.Background(), remove, []time.Duration{50 * time.Millisecond, 200 * time.Millisecond, 750 * time.Millisecond, 2 * time.Second})
		}
	}, nil
}

func retryRemoval(ctx context.Context, remove func() error, delays []time.Duration) {
	for _, delay := range delays {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
			_ = remove()
		}
	}
}

func sweepCaptures(root *os.Root, before time.Time) {
	d, err := root.Open(".")
	if err != nil {
		return
	}
	defer d.Close()
	for {
		entries, err := d.ReadDir(128)
		for _, entry := range entries {
			if !captureName.MatchString(entry.Name()) {
				continue
			}
			info, err := root.Lstat(entry.Name())
			if err == nil && info.Mode().IsRegular() && info.ModTime().Before(before) {
				if now, e := root.Lstat(entry.Name()); e == nil && os.SameFile(info, now) && now.ModTime().Before(before) {
					_ = root.Remove(entry.Name())
				}
			}
		}
		if err != nil || len(entries) == 0 {
			return
		}
	}
}
