package host

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
)

func TestProbeRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p ProbeCache
		var calls atomic.Int32
		probe := func(context.Context, *host.AppleVirtualizationStatus) error {
			if calls.Add(1) == 1 {
				return os.ErrNotExist
			}
			return nil
		}
		for range 2 {
			if p.Check(t.Context(), nil, probe).State != host.NotReady {
				t.Fatal("negative cache")
			}
		}
		time.Sleep(4 * time.Second)
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				if !p.Check(t.Context(), nil, probe).Ready {
					t.Error("did not recover")
				}
			})
		}
		wg.Wait()
		if calls.Load() != 2 {
			t.Fatal(calls.Load())
		}
		p.Invalidate(false)
		if !p.Check(t.Context(), nil, probe).Ready || calls.Load() != 3 {
			t.Fatal("refresh")
		}
		time.Sleep(61 * time.Second)
		if !p.Check(t.Context(), nil, probe).Ready || calls.Load() != 4 {
			t.Fatal("success expiry")
		}
	})
}

func TestProbeCancellationAndReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var p ProbeCache
		var calls atomic.Int32
		probe := func(ctx context.Context, _ *host.AppleVirtualizationStatus) error {
			if calls.Add(1) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		result := make(chan *host.AppleVirtualizationStatus, 1)
		go func() { result <- p.Check(t.Context(), nil, probe) }()
		synctest.Wait()
		waiter, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if p.Check(waiter, nil, probe).Ready {
			t.Fatal("cancelled waiter")
		}
		p.Invalidate(false)
		if !p.Check(t.Context(), nil, probe).Ready || !(<-result).Ready || calls.Load() != 2 {
			t.Fatal("stale result")
		}
		p.Invalidate(false)
		slow := func(ctx context.Context, _ *host.AppleVirtualizationStatus) error { <-ctx.Done(); return ctx.Err() }
		if p.Check(t.Context(), nil, slow).Detail != context.DeadlineExceeded.Error() {
			t.Fatal("timeout")
		}
		p.Invalidate(false)
		go func() { result <- p.Check(t.Context(), nil, slow) }()
		synctest.Wait()
		p.Invalidate(true)
		if (<-result).Ready || p.Check(t.Context(), nil, probe).Ready {
			t.Fatal("closed")
		}
	})
}

func TestRunnerIdentity(t *testing.T) {
	var p ProbeCache
	dir := t.TempDir()
	identify := func() os.FileInfo { info, _ := os.Stat(dir); return info }
	if p.Check(t.Context(), nil, func(context.Context, *host.AppleVirtualizationStatus) error { return os.ErrPermission }).State != host.AuthorizationRequired {
		t.Fatal("permission")
	}
	if !p.Check(t.Context(), identify, func(context.Context, *host.AppleVirtualizationStatus) error { return nil }).Ready {
		t.Fatal("replacement")
	}
}

func TestProbeIgnoresLateAnswerAfterFileReplacement(t *testing.T) {
	var p ProbeCache
	path := filepath.Join(t.TempDir(), "helper")
	if err := os.WriteFile(path, []byte("old"), 0700); err != nil {
		t.Fatal(err)
	}
	// On Windows os.Stat may resolve the file ID by path only when SameFile
	// runs, after the replacement. Capture the ID from the original handle.
	identify := func() os.FileInfo {
		f, err := os.Open(path)
		if err != nil {
			t.Error(err)
			return nil
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			t.Error(err)
		}
		return info
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	probe := func(context.Context, *host.AppleVirtualizationStatus) error {
		if calls.Add(1) == 1 {
			close(started)
			<-finish
			return os.ErrPermission
		}
		return nil
	}
	first := make(chan *host.AppleVirtualizationStatus, 1)
	go func() { first <- p.Check(ctx, identify, probe) }()
	select {
	case <-started:
	case <-ctx.Done():
		close(finish)
		t.Fatal("initial probe did not start")
	}
	if err := os.Rename(path, path+".old"); err != nil {
		close(finish)
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new"), 0700); err != nil {
		close(finish)
		t.Fatal(err)
	}
	latest := p.Check(ctx, identify, probe)
	close(finish)
	original := <-first
	if !latest.Ready || !original.Ready || !p.Check(ctx, identify, probe).Ready || calls.Load() != 2 {
		t.Fatal("stale helper result")
	}
}
