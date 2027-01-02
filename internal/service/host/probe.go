package host

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// FyRunStatus describes the selected package, independently of the default
// runner and the host's virtualization readiness. No binary is run by doctor.
type FyRunStatus struct {
	Runtime  *rt.Installed `json:"runtime,omitempty"`
	State    string        `json:"state"`
	MacOSQ35 bool          `json:"x86-macos-q35"`
}

func probeFyRun(inst *rt.Installed, scanFailed bool) FyRunStatus {
	status := FyRunStatus{Runtime: inst, State: host.NotReady}
	switch {
	case scanFailed:
		status.State = host.Failed
	case inst == nil:
	case inst.CheckFyRun() != nil:
		status.State = host.Failed
	default:
		status.State = host.Ready
		status.MacOSQ35 = inst.CheckFyRunMacOS() == nil
	}
	return status
}

type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	status  host.AppleVirtualizationStatus
	file    os.FileInfo
	expires time.Time
}

// ProbeCache belongs to one application lifetime. Waiters can leave without
// cancelling a shared command. A detached flight never publishes into its successor.
type ProbeCache struct {
	mu      sync.Mutex
	current *flight
	closed  bool
}

func (p *ProbeCache) Invalidate(shutdown bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = p.closed || shutdown
	if p.current != nil {
		p.current.cancel()
		p.current = nil
	}
}

func sameRunner(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return os.SameFile(a, b) && a.ModTime() == b.ModTime() && a.Mode() == b.Mode() && a.Size() == b.Size()
}

func (p *ProbeCache) Check(ctx context.Context, identify func() os.FileInfo, probe func(context.Context, *host.AppleVirtualizationStatus) error) *host.AppleVirtualizationStatus {
	for {
		if ctx.Err() != nil {
			return probeStatus(ctx.Err())
		}
		var file os.FileInfo
		if identify != nil {
			file = identify()
		}
		p.mu.Lock()
		if ctx.Err() != nil {
			p.mu.Unlock()
			return probeStatus(ctx.Err())
		}
		if p.closed {
			p.mu.Unlock()
			return probeStatus(context.Canceled)
		}
		f := p.current
		if f == nil || !sameRunner(f.file, file) || (!f.expires.IsZero() && time.Now().After(f.expires)) {
			if f != nil {
				f.cancel()
			}
			run, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			f = &flight{done: make(chan struct{}), cancel: cancel, file: file}
			p.current = f
			go func(f *flight) {
				defer cancel()
				st := probeStatus(nil)
				if err := probe(run, st); err != nil {
					st = probeStatus(err)
				}
				ttl := time.Minute
				if !st.Ready {
					ttl = 3 * time.Second
				}
				p.mu.Lock()
				f.status = *st
				f.expires = time.Now().Add(ttl)
				close(f.done)
				p.mu.Unlock()
			}(f)
		}
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return probeStatus(ctx.Err())
		case <-f.done:
			p.mu.Lock()
			valid := f == p.current
			p.mu.Unlock()
			if valid {
				s := f.status
				return &s
			}
		}
	}
}

func probeStatus(err error) *host.AppleVirtualizationStatus {
	if err == nil {
		return &host.AppleVirtualizationStatus{Ready: true, State: host.Ready}
	}
	state := host.Failed
	if errors.Is(err, os.ErrNotExist) {
		state = host.NotReady
	}
	if errors.Is(err, os.ErrPermission) {
		state = host.AuthorizationRequired
	}
	return &host.AppleVirtualizationStatus{State: state, Detail: host.RedactText(err.Error())}
}
