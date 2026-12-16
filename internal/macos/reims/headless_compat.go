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

type startHeadlessProbeKey struct {
	path  string
	mtime int64
}

type startHeadlessProbeCall struct {
	done chan struct{}
	ok   bool
	err  error
}

var (
	startHeadlessProbeMu       sync.Mutex
	startHeadlessProbeCache    = map[startHeadlessProbeKey]bool{}
	startHeadlessProbeInFlight = map[startHeadlessProbeKey]*startHeadlessProbeCall{}
	startHeadlessOption        = regexp.MustCompile(`(?m)(?:^|\s)--headless(?:\s|,|=|$)`)
)

// ReimsCTLSupportsStartHeadless reports whether `reims-ctl start --help`
// advertises `--headless`. Unlike legacy option probes, a failed probe returns
// false so older runtimes degrade cleanly instead of receiving an unknown flag.
func ReimsCTLSupportsStartHeadless(binaryPath string, env []string) bool {
	ok, err := probeReimsCTLSupportsStartHeadless(binaryPath, env)
	return err == nil && ok
}

func probeReimsCTLSupportsStartHeadless(binaryPath string, env []string) (bool, error) {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return false, os.ErrNotExist
	}
	info, err := os.Stat(binaryPath)
	if err != nil {
		return false, err
	}
	key := startHeadlessProbeKey{path: binaryPath, mtime: info.ModTime().UnixNano()}
	startHeadlessProbeMu.Lock()
	if cached, found := startHeadlessProbeCache[key]; found {
		startHeadlessProbeMu.Unlock()
		return cached, nil
	}
	if call := startHeadlessProbeInFlight[key]; call != nil {
		startHeadlessProbeMu.Unlock()
		<-call.done
		return call.ok, call.err
	}
	call := &startHeadlessProbeCall{done: make(chan struct{})}
	startHeadlessProbeInFlight[key] = call
	startHeadlessProbeMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var output bytes.Buffer
	client := Client{Binary: binaryPath, Env: env}
	err = client.runWithEnv(ctx, "NO_COLOR=1", &output, &output, "start", "--help")
	startHeadlessProbeMu.Lock()
	call.err = err
	if err == nil {
		clean := ansiCSI.ReplaceAllString(output.String(), "")
		call.ok = startHeadlessOption.MatchString(clean)
		startHeadlessProbeCache[key] = call.ok
	}
	delete(startHeadlessProbeInFlight, key)
	close(call.done)
	startHeadlessProbeMu.Unlock()
	return call.ok, call.err
}

func (c *Client) SupportsStartHeadless() bool {
	return ReimsCTLSupportsStartHeadless(c.Binary, c.Env)
}
