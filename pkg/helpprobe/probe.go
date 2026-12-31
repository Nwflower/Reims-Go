// Package helpprobe caches capabilities advertised by a runtime executable.
package helpprobe

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type helpProbeKey struct {
	path  string
	mtime int64
}

type helpProbeCall struct {
	done chan struct{}
	ok   bool
	err  error
}

// Each option owns its cache. Only successful help invocations are cached.
type Probe struct {
	command string
	option  *regexp.Regexp
	run     func(context.Context, []string, string, ...string) ([]byte, error)
	mu      sync.Mutex
	cache   map[helpProbeKey]bool
	pending map[helpProbeKey]*helpProbeCall
}

var ansiCSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func New(command, flag string, run func(context.Context, []string, string, ...string) ([]byte, error)) *Probe {
	return &Probe{
		command: command,
		option:  regexp.MustCompile("(?m)(?:^|\\s)" + regexp.QuoteMeta(flag) + "(?:\\s|,|=|$)"),
		run:     run,
		cache:   make(map[helpProbeKey]bool),
		pending: make(map[helpProbeKey]*helpProbeCall),
	}
}

func (p *Probe) Check(binaryPath string, env []string) (bool, error) {
	return p.CheckContext(context.Background(), binaryPath, env)
}

func (p *Probe) CheckContext(ctx context.Context, binaryPath string, env []string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return false, os.ErrNotExist
	}
	info, err := os.Stat(binaryPath)
	if err != nil {
		return false, err
	}
	key := helpProbeKey{path: binaryPath, mtime: info.ModTime().UnixNano()}
	p.mu.Lock()
	if cached, found := p.cache[key]; found {
		p.mu.Unlock()
		return cached, nil
	}
	if call := p.pending[key]; call != nil {
		p.mu.Unlock()
		select {
		case <-call.done:
			return call.ok, call.err
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	call := &helpProbeCall{done: make(chan struct{})}
	p.pending[key] = call
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if env == nil {
		env = os.Environ()
	}
	output, err := p.run(ctx, append(slices.Clip(env), "NO_COLOR=1"), binaryPath, p.command, "--help")
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	p.mu.Lock()
	call.err = err
	if err == nil {
		call.ok = p.option.Match(ansiCSI.ReplaceAll(output, nil))
		p.cache[key] = call.ok
	}
	delete(p.pending, key)
	close(call.done)
	p.mu.Unlock()
	return call.ok, call.err
}
