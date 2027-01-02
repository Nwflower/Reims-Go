// Package corectl provides the Core's single-instance control plane. Desktop UI
// children do not own an instance lock or publish a discovery record.
package corectl

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	DefaultInstanceID = "reims-go-9d3f6c1e"
	protocolVersion   = 1
	recordName        = "core-instance.json"
)

var (
	ErrAlreadyRunning               = errors.New("Core instance lock held")
	ErrNotRunning                   = errors.New("Core not running")
	ErrUnavailable                  = errors.New("Core is starting or unavailable")
	ErrUpdateBlockedByNativeSession = errors.New("update blocked by native session or unfinished native journal")
)

// The record is itself the credential file. Publishing both in a single
// atomic write avoids observing a token from a different generation.
type record struct {
	processid.Identity
	Version    int           `json:"version"`
	Endpoint   string        `json:"endpoint"`
	Token      coreipc.Token `json:"token"`
	ExePath    string        `json:"exe_path"`
	AppVersion string        `json:"app_version"`
}

// IsolatedCloseID addresses only the isolated desktop which launched this
// guest. It never participates in ordinary single-instance discovery.
func IsolatedCloseID(pid int) string { return "isolated-close-" + strconv.Itoa(pid) }

func instanceDir(id string) (string, error) {
	if !filepath.IsLocal(id) || strings.ContainsAny(id, `/\:`) || strings.HasSuffix(id, ".") || strings.TrimSpace(id) != id {
		return "", errors.New("invalid Core instance ID")
	}
	if strings.HasPrefix(id, "isolated-close-") {
		location := os.Getenv("REIMS_GO_LOCATION_FILE")
		if os.Getenv("REIMS_GO_FIRST_RUN") != "1" {
			return "", errors.New("not an isolated desktop")
		}
		if filepath.IsAbs(location) {
			return filepath.Join(location+".desktop", id), nil
		}
	}
	dir, err := configBase()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "reims-go", "core", id), nil
}

type InstanceLock struct {
	mu      sync.Mutex
	dir     string
	release func()
	server  *server
}

func AcquireInstanceLock(instanceID string) (*InstanceLock, error) {
	dir, err := instanceDir(instanceID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	release, err := takeLock(dir)
	if err != nil {
		return nil, err
	}
	if err := privateDir(dir); err != nil {
		release()
		return nil, err
	}
	if err := removeRecord(dir); err != nil {
		release()
		return nil, err
	}
	return &InstanceLock{dir: dir, release: release}, nil
}

func removeRecord(dir string) error {
	err := os.Remove(filepath.Join(dir, recordName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Start publishes only after the authenticated listener is ready.
func (l *InstanceLock) Start(opts Options) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.release == nil || l.server != nil {
		return errors.New("Core lock closed or already serving")
	}
	if strings.TrimSpace(opts.AppVersion) == "" || opts.DataRoot == nil {
		return errors.New("missing Core version or data root")
	}
	if (opts.Drain != nil || opts.Resume != nil || opts.Quit != nil) && (opts.Drain == nil || opts.Resume == nil || opts.Quit == nil) {
		return errors.New("Core update requires drain, resume and quit callbacks")
	}
	id, err := processid.Current()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	r := record{Identity: id, Version: protocolVersion, ExePath: exe, AppVersion: opts.AppVersion}
	r.Token.Generate()
	s := &server{opts: opts, id: id, stop: make(chan struct{})}
	cfg := coreipc.Config{Token: r.Token, Role: "core", Expected: coreipc.Peer{Role: "cli"}, Handle: s.handle}
	s.listener, err = cfg.Listen()
	if err != nil {
		return err
	}
	r.Endpoint = s.listener.Endpoint()
	if err := atomicfile.WriteJSON(filepath.Join(l.dir, recordName), r, 0600); err != nil {
		s.listener.Close()
		return err
	}
	l.server = s
	s.serve()
	return nil
}

// Close cancels outstanding RPCs and joins handlers before dropping ownership.
// Call it outside RPC callbacks.
func (l *InstanceLock) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.release == nil {
		return nil
	}
	defer l.release()
	l.release = nil
	err := removeRecord(l.dir)
	if s := l.server; s != nil {
		close(s.stop)
		err = errors.Join(err, s.listener.Close())
		s.wg.Wait()
		if s.committedRelease != nil {
			s.committedRelease()
		}
	}
	return err
}
