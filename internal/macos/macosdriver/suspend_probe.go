package macosdriver

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

type suspendIdentity struct {
	commit, exe, dll string
	size, modified   int64
	pid              int
	created          int64
}

type suspendEntry struct {
	key       suspendIdentity
	supported atomic.Bool
}

// Keep only the most recent result per control endpoint and one offline
// runtime. A late probe cannot publish into a replacement process's entry.
type suspendCache struct {
	mu      sync.Mutex
	entries map[string]*suspendEntry
}

func (c *suspendCache) lookup(slot string, key suspendIdentity, probe func(context.Context) bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[slot]; entry != nil && entry.key == key {
		return entry.supported.Load()
	}
	if c.entries == nil {
		c.entries = make(map[string]*suspendEntry)
	}
	entry := &suspendEntry{key: key}
	c.entries[slot] = entry
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		entry.supported.Store(probe(ctx))
	}()
	return false
}

func (c *suspendCache) supported(active rt.Installed, dir string, live *fyrun.RuntimeState) bool {
	if active.Dir == "" || !active.Manifest.HasCapability(rt.FyRunMacOSCapability) {
		return false
	}
	key := suspendIdentity{commit: active.Commit, exe: active.ControlPath(), dll: filepath.Join(active.Dir, "bin", "reims_vgpu_c.dll")}
	if live != nil {
		if live.CreatedAt <= 0 || live.Endpoint != fyrun.ControlEndpoint(dir) {
			return false
		}
		key.pid, key.created = live.PID, live.CreatedAt
		endpoint := live.Endpoint
		return c.lookup(endpoint, key, func(ctx context.Context) bool { return fyrun.RunningSuspendSupported(ctx, endpoint) })
	}
	fi, err := os.Stat(key.dll)
	if err != nil {
		return false
	}
	key.size, key.modified = fi.Size(), fi.ModTime().UnixNano()
	return c.lookup("", key, func(ctx context.Context) bool { return fyrun.ProbeSuspend(ctx, key.exe, key.dll) })
}
