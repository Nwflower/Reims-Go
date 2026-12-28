package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"
)

// compressedAssetsFS wraps an embedded frontend dist filesystem so files stored
// as "<name>.gz" are exposed transparently under "<name>" with accurate
// uncompressed sizes and seekable readers for Wails AssetServer. Plain
// uncompressed files (e.g. .woff2 or dev builds) pass through untouched.
type compressedAssetsFS struct {
	base fs.FS
}

func newCompressedAssetsFS(base fs.FS) fs.FS {
	return compressedAssetsFS{base: base}
}

func (c compressedAssetsFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	f, err := c.base.Open(name)
	if err == nil {
		info, statErr := f.Stat()
		if statErr == nil && info.IsDir() {
			if rdf, ok := f.(fs.ReadDirFile); ok {
				return &compressedDirFile{ReadDirFile: rdf, base: c.base, dir: name}, nil
			}
		}
		return f, nil
	}
	if !errors.Is(err, fs.ErrNotExist) || name == "." || strings.HasSuffix(name, ".gz") {
		return nil, err
	}
	gzFile, gzErr := c.base.Open(name + ".gz")
	if gzErr != nil {
		return nil, err
	}
	defer gzFile.Close()
	raw, gunzipErr := gunzipAll(gzFile)
	if gunzipErr != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: gunzipErr}
	}
	var modTime time.Time
	if info, statErr := gzFile.Stat(); statErr == nil {
		modTime = info.ModTime()
	}
	return &decompressedAssetFile{
		name:    path.Base(name),
		r:       bytes.NewReader(raw),
		size:    int64(len(raw)),
		modTime: modTime,
	}, nil
}

func (c compressedAssetsFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(c.base, name)
	if err != nil {
		return nil, err
	}
	return stripGzDirEntries(c.base, name, entries), nil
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
			out = append(out, compressedDirEntry{base: base, dir: dir, rawName: e.Name(), logicalName: logical, entry: e})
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
	rawName     string
	logicalName string
	entry       fs.DirEntry
}

func (e compressedDirEntry) Name() string      { return e.logicalName }
func (e compressedDirEntry) IsDir() bool       { return false }
func (e compressedDirEntry) Type() fs.FileMode { return e.entry.Type() }
func (e compressedDirEntry) Info() (fs.FileInfo, error) {
	full := e.rawName
	if e.dir != "" && e.dir != "." {
		full = path.Join(e.dir, e.rawName)
	}
	f, err := e.base.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := gunzipAll(f)
	if err != nil {
		return nil, err
	}
	var modTime time.Time
	if info, statErr := f.Stat(); statErr == nil {
		modTime = info.ModTime()
	}
	return decompressedAssetInfo{name: e.logicalName, size: int64(len(raw)), modTime: modTime}, nil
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
