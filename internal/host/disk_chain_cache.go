package host

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Disk headers can change in place without a visible metadata change.
// Bound staleness without reading any image header on ordinary cache hits.
const chainRecheckInterval = time.Minute

// The cache serves host reports only. Disk operations and direct depth
// inspections always read the current headers.
var chainRoots = struct {
	sync.Mutex
	roots map[string]*chainCache
}{roots: make(map[string]*chainCache)}

type chainCache struct {
	mu        sync.Mutex
	files     map[string]chainVersion
	configs   map[string][sha256.Size]byte
	recheckAt time.Time
	issues    []BackingChainIssue
}

func chainsForRoot(root string) *chainCache {
	root = filepath.Clean(root)
	chainRoots.Lock()
	defer chainRoots.Unlock()
	if cache := chainRoots.roots[root]; cache != nil {
		return cache
	}
	// Bound retention when switching data roots. No I/O under the global lock.
	if len(chainRoots.roots) >= 8 {
		for key := range chainRoots.roots {
			delete(chainRoots.roots, key)
			break
		}
	}
	cache := new(chainCache)
	chainRoots.roots[root] = cache
	return cache
}

// InvalidateVMDiskChains discards the report even for a replacement that
// preserves file sizes and timestamps. An in-progress scan cannot republish it.
func InvalidateVMDiskChains(dataRoot string) {
	chainRoots.Lock()
	defer chainRoots.Unlock()
	delete(chainRoots.roots, filepath.Clean(dataRoot))
}

type chainVersion struct {
	exists   bool
	size     int64
	modified time.Time
	mode     uint32 // Unix mode or Windows file attributes
	id       chainFileID
}

type chainFileID struct {
	volume uint64
	index  uint64
}

func (c *chainCache) valid() bool {
	if !time.Now().Before(c.recheckAt) {
		return false
	}
	for path, old := range c.files {
		if version, ok := chainFileVersion(path); !ok || version != old {
			return false
		}
	}
	// Small vm.toml files may be atomically replaced or overwritten with
	// identical timestamps and sizes. Validate the exact bytes we parsed.
	for path, digest := range c.configs {
		raw, err := os.ReadFile(path)
		if err != nil || sha256.Sum256(raw) != digest {
			return false
		}
	}
	return c.files != nil
}

func inspectVMDiskChains(root string, read func(string) (string, bool, error)) []BackingChainIssue {
	c := chainsForRoot(root)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.valid() {
		s := chainScan{
			files: make(map[string]chainVersion), configs: make(map[string][sha256.Size]byte),
			links: make(map[string]chainLink), read: read, cacheable: true,
		}
		c.recheckAt = time.Now().Add(chainRecheckInterval)
		c.issues = s.scan(filepath.Join(root, "data", "reims-ctl", "vms"))
		if !s.cacheable {
			// Do not retain missing roots or transient I/O failures.
			InvalidateVMDiskChains(root)
			c.files, c.configs = nil, nil
		} else {
			c.files, c.configs = s.files, s.configs
		}
	}
	return slices.Clone(c.issues)
}

type chainLink struct {
	path    string
	present bool
	err     error
}

type chainScan struct {
	files     map[string]chainVersion
	configs   map[string][sha256.Size]byte
	links     map[string]chainLink
	read      func(string) (string, bool, error)
	cacheable bool
}

func (s *chainScan) configBytes(path string) []byte {
	if !s.track(path) {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		s.cacheable = false
		return nil
	}
	s.configs[path] = sha256.Sum256(raw)
	return raw
}

func (s *chainScan) track(path string) bool {
	version, ok := chainFileVersion(path)
	s.cacheable = s.cacheable && ok
	s.files[path] = version
	return version.exists
}

// Memoize only individual edges. Depth limits and cycle detection depend on
// the starting disk and must remain local to each walk.
func (s *chainScan) backing(path string) (string, bool, error) {
	path = filepath.Clean(path)
	link, ok := s.links[path]
	if !ok {
		if s.track(path) {
			link.path, link.present, link.err = s.read(path)
			var pathErr *os.PathError
			if errors.As(link.err, &pathErr) {
				s.cacheable = false // sharing violations can clear without an mtime change
			}
		} else {
			link.err = os.ErrNotExist
		}
		s.links[path] = link
	}
	return link.path, link.present, link.err
}
