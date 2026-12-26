package reims

import (
	"bytes"
	"context"
	"os"
	"regexp"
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
type helpProbe struct {
	command string
	option  *regexp.Regexp
	mu      sync.Mutex
	cache   map[helpProbeKey]bool
	pending map[helpProbeKey]*helpProbeCall
}

func newHelpProbe(command, flag string) *helpProbe {
	return &helpProbe{
		command: command,
		option:  regexp.MustCompile("(?m)(?:^|\\s)" + regexp.QuoteMeta(flag) + "(?:\\s|,|=|$)"),
		cache:   make(map[helpProbeKey]bool),
		pending: make(map[helpProbeKey]*helpProbeCall),
	}
}

func (p *helpProbe) check(binaryPath string, env []string) (bool, error) {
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
		<-call.done
		return call.ok, call.err
	}
	call := &helpProbeCall{done: make(chan struct{})}
	p.pending[key] = call
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var output bytes.Buffer
	client := Client{Binary: binaryPath, Env: env}
	err = client.runWithEnv(ctx, "NO_COLOR=1", &output, &output, p.command, "--help")
	p.mu.Lock()
	call.err = err
	if err == nil {
		call.ok = p.option.Match(ansiCSI.ReplaceAll(output.Bytes(), nil))
		p.cache[key] = call.ok
	}
	delete(p.pending, key)
	close(call.done)
	p.mu.Unlock()
	return call.ok, call.err
}
