package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"
)

// compressedAssetsFS wraps an embedded frontend dist filesystem so files stored
// as "<name>.gz" are exposed transparently under "<name>" with accurate
// uncompressed sizes and seekable readers for Wails AssetServer. Plain
// uncompressed files (e.g. .woff2 or dev builds) pass through untouched.
type compressedAssetsFS struct {
	base  fs.FS
	cache sync.Map // logical embedded path -> *compressedAsset
}

type compressedAsset struct {
	once    sync.Once
	raw     []byte
	modTime time.Time
	err     error
}

func newCompressedAssetsFS(base fs.FS) fs.FS {
	return &compressedAssetsFS{base: base}
}

func (c *compressedAssetsFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := c.base.Open(name)
	if err == nil {
		info, statErr := f.Stat()
		if statErr == nil && info.IsDir() {
			if rdf, ok := f.(fs.ReadDirFile); ok {
				return &compressedDirFile{ReadDirFile: rdf, base: c, dir: name}, nil
			}
		}
		return f, nil
	}
	if !errors.Is(err, fs.ErrNotExist) || name == "." || strings.HasSuffix(name, ".gz") {
		return nil, err
	}
	asset := &compressedAsset{}
	cacheable := strings.HasPrefix(name, "frontend/dist/")
	if cacheable {
		v, _ := c.cache.LoadOrStore(name, asset)
		asset = v.(*compressedAsset)
	}
	asset.once.Do(func() {
		gzFile, openErr := c.base.Open(name + ".gz")
		if openErr != nil {
			asset.err = err // Preserve the original logical path.
			return
		}
		defer gzFile.Close()
		if info, statErr := gzFile.Stat(); statErr == nil {
			asset.modTime = info.ModTime()
		}
		asset.raw, asset.err = gunzipAll(gzFile)
		if asset.err != nil {
			asset.err = &fs.PathError{Op: "open", Path: name, Err: asset.err}
		}
	})
	if asset.err != nil {
		if cacheable {
			c.cache.CompareAndDelete(name, asset) // Don't retain arbitrary misses.
		}
		return nil, asset.err
	}
	return &decompressedAssetFile{
		name:    path.Base(name),
		r:       bytes.NewReader(asset.raw),
		size:    int64(len(asset.raw)),
		modTime: asset.modTime,
	}, nil
}

func (c *compressedAssetsFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(c.base, name)
	if err != nil {
		return nil, err
	}
	return stripGzDirEntries(c, name, entries), nil
}

func stripGzDirEntries(base fs.FS, dir string, entries []fs.DirEntry) []fs.DirEntry {
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !e.IsDir() && !strings.HasSuffix(e.Name(), ".gz") {
			seen[e.Name()] = true
		}
	}
	out := make([]fs.DirEntry, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".gz") {
			logical := strings.TrimSuffix(e.Name(), ".gz")
			if seen[logical] {
				continue
			}
			out = append(out, compressedDirEntry{base: base, dir: dir, logicalName: logical, entry: e})
			continue
		}
		out = append(out, e)
	}
	return out
}

type compressedDirFile struct {
	fs.ReadDirFile
	base fs.FS
	dir  string
}

func (d *compressedDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	entries, err := d.ReadDirFile.ReadDir(n)
	return stripGzDirEntries(d.base, d.dir, entries), err
}

type compressedDirEntry struct {
	base        fs.FS
	dir         string
	logicalName string
	entry       fs.DirEntry
}

func (e compressedDirEntry) Name() string      { return e.logicalName }
func (e compressedDirEntry) IsDir() bool       { return false }
func (e compressedDirEntry) Type() fs.FileMode { return e.entry.Type() }
func (e compressedDirEntry) Info() (fs.FileInfo, error) {
	return fs.Stat(e.base, path.Join(e.dir, e.logicalName))
}

type decompressedAssetFile struct {
	name    string
	r       *bytes.Reader
	size    int64
	modTime time.Time
}

func (f *decompressedAssetFile) Stat() (fs.FileInfo, error) {
	return decompressedAssetInfo{name: f.name, size: f.size, modTime: f.modTime}, nil
}
func (f *decompressedAssetFile) Read(p []byte) (int, error)              { return f.r.Read(p) }
func (f *decompressedAssetFile) ReadAt(p []byte, off int64) (int, error) { return f.r.ReadAt(p, off) }
func (f *decompressedAssetFile) Seek(off int64, whence int) (int64, error) {
	return f.r.Seek(off, whence)
}
func (f *decompressedAssetFile) Close() error { return nil }

type decompressedAssetInfo struct {
	name    string
	size    int64
	modTime time.Time
}

func (fi decompressedAssetInfo) Name() string       { return fi.name }
func (fi decompressedAssetInfo) Size() int64        { return fi.size }
func (fi decompressedAssetInfo) Mode() fs.FileMode  { return 0o444 }
func (fi decompressedAssetInfo) ModTime() time.Time { return fi.modTime }
func (fi decompressedAssetInfo) IsDir() bool        { return false }
func (fi decompressedAssetInfo) Sys() any           { return nil }

func gunzipAll(r io.Reader) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	return io.ReadAll(gz)
}
