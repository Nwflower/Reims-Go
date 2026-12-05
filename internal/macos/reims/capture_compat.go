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

type captureProbeKey struct {
	path  string
	mtime int64
}

type captureProbeCall struct {
	done chan struct{}
	ok   bool
	err  error
}

var (
	captureProbeMu       sync.Mutex
	captureProbeCache    = map[captureProbeKey]bool{}
	captureProbeInFlight = map[captureProbeKey]*captureProbeCall{}
	captureOption        = regexp.MustCompile(`(?m)(?:^|\s)--capture(?:\s|,|=|$)`)
)

// ReimsCTLAllowsSetCapture keeps the legacy option unless set --help
// successfully confirms that the runtime removed it.
func ReimsCTLAllowsSetCapture(binaryPath string, env []string) bool {
	ok, err := probeReimsCTLSupportsCapture(binaryPath, env)
	return err != nil || ok
}

func probeReimsCTLSupportsCapture(binaryPath string, env []string) (bool, error) {
	binaryPath = strings.TrimSpace(binaryPath)
	if binaryPath == "" {
		return false, os.ErrNotExist
	}
	info, err := os.Stat(binaryPath)
	if err != nil {
		return false, err
	}
	key := captureProbeKey{path: binaryPath, mtime: info.ModTime().UnixNano()}
	captureProbeMu.Lock()
	if cached, found := captureProbeCache[key]; found {
		captureProbeMu.Unlock()
		return cached, nil
	}
	if call := captureProbeInFlight[key]; call != nil {
		captureProbeMu.Unlock()
		<-call.done
		return call.ok, call.err
	}
	call := &captureProbeCall{done: make(chan struct{})}
	captureProbeInFlight[key] = call
	captureProbeMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var output bytes.Buffer
	client := Client{Binary: binaryPath, Env: env}
	err = client.run(ctx, &output, &output, "set", "--help")
	captureProbeMu.Lock()
	call.err = err
	if err == nil {
		call.ok = captureOption.Match(output.Bytes())
		captureProbeCache[key] = call.ok
	}
	delete(captureProbeInFlight, key)
	close(call.done)
	captureProbeMu.Unlock()
	return call.ok, call.err
}

func (c *Client) AllowsSetCapture() bool {
	return ReimsCTLAllowsSetCapture(c.Binary, c.Env)
}
