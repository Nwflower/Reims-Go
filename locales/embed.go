package locales

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"io/fs"
	"path"
	"sync"
	"time"
)

//go:embed catalogs.tar.gz
var catalogsTarGz []byte

// FS exposes the canonical zh-CN and en-US JSON message catalogs (including
// $comment translator context and $params metadata) from a single gzipped tar
// archive for backend i18n loading, CLI scaffolding (`reims-go plugin locale
// init`), and static validation (`locale check`).
var FS fs.ReadFileFS = &compressedCatalogFS{}

type compressedCatalogFS struct {
	once  sync.Once
	files map[string][]byte
	err   error
}

func (c *compressedCatalogFS) load() error {
	c.once.Do(func() {
		gz, err := gzip.NewReader(bytes.NewReader(catalogsTarGz))
		if err != nil {
			c.err = err
			return
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		files := make(map[string][]byte, 16)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				c.err = err
				return
			}
			if hdr.Typeflag != tar.TypeReg {
				continue
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				c.err = err
				return
			}
			files[path.Clean(hdr.Name)] = data
		}
		c.files = files
	})
	return c.err
}

func (c *compressedCatalogFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrInvalid}
	}
	if err := c.load(); err != nil {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: err}
	}
	raw, ok := c.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "readfile", Path: name, Err: fs.ErrNotExist}
	}
	out := make([]byte, len(raw))
	copy(out, raw)
	return out, nil
}

func (c *compressedCatalogFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if err := c.load(); err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	raw, ok := c.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &memFile{name: path.Base(name), r: bytes.NewReader(raw), size: int64(len(raw))}, nil
}

type memFile struct {
	name string
	r    *bytes.Reader
	size int64
}

func (f *memFile) Stat() (fs.FileInfo, error) { return memFileInfo{name: f.name, size: f.size}, nil }
func (f *memFile) Read(p []byte) (int, error) { return f.r.Read(p) }
func (f *memFile) Close() error               { return nil }

type memFileInfo struct {
	name string
	size int64
}

func (fi memFileInfo) Name() string       { return fi.name }
func (fi memFileInfo) Size() int64        { return fi.size }
func (fi memFileInfo) Mode() fs.FileMode  { return 0o444 }
func (fi memFileInfo) ModTime() time.Time { return time.Time{} }
func (fi memFileInfo) IsDir() bool        { return false }
func (fi memFileInfo) Sys() any           { return nil }
