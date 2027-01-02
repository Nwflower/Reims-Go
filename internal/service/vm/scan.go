package vm

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
)

// InventoryKey fences a scan across root switches (including A-B-A), driver
// replacement and explicit invalidations within the same root.
type InventoryKey struct {
	Root                 string
	Generation, Revision uint64
	Service              *lifecycle.Service
}

// Observation travels with the initiating read, even for late joiners.
type Observation struct {
	Key                    InventoryKey
	Order, Grants, Prompts uint64
}

type Scan struct {
	Observation
	Started time.Time
	Rows    []driver.VMListItem
	Live    map[string]driver.VMListItem // immutable index when already built by the poller
	Err     error
}

func (s Scan) Lookup(id, name string) (driver.VMListItem, bool) {
	if s.Err != nil {
		return driver.VMListItem{}, false
	}
	ref := driver.NewVMRef(id, name)
	if s.Live != nil {
		vm, ok := s.Live[ref.Key()]
		return vm, ok
	}
	return FindListed(s.Rows, ref.DriverID, name)
}

type flight struct {
	scan    Scan
	done    chan struct{}
	cancel  context.CancelFunc
	readers int
}

// Scanner shares only in-flight reads. Each caller can leave independently.
// Results are immutable; a writer must take its own copy.
type Scanner struct {
	mu       sync.Mutex
	pending  map[InventoryKey]*flight
	sequence atomic.Uint64
}

func (s *Scanner) Next() uint64 { return s.sequence.Add(1) }

// Recheck deliberately bypasses pending reads for operations that must
// observe events preceding this call (such as a confirmation or deletion).
func Recheck(ctx context.Context, key InventoryKey) ([]driver.VMListItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := ListItems(ctx, key.Service)
	for i := range rows {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		rows[i], _ = resolveProcess(rows[i])
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return rows, err
}

func (s *Scanner) List(ctx context.Context, sample Observation) Scan {
	key := sample.Key
	if err := ctx.Err(); err != nil {
		return Scan{Observation: sample, Err: err}
	}
	s.mu.Lock()
	f := s.pending[key]
	if f == nil {
		if s.pending == nil {
			s.pending = make(map[InventoryKey]*flight)
		}
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &flight{scan: Scan{Observation: sample, Started: time.Now()}, done: make(chan struct{}), cancel: cancel}
		s.pending[key] = f
		go func() {
			defer cancel()
			f.scan.Rows, f.scan.Err = Recheck(work, key)
			s.mu.Lock()
			if s.pending[key] == f {
				delete(s.pending, key)
			}
			close(f.done)
			s.mu.Unlock()
		}()
	}
	f.readers++
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.scan
	case <-ctx.Done():
		s.mu.Lock()
		f.readers--
		if f.readers == 0 && s.pending[key] == f {
			delete(s.pending, key)
			f.cancel()
		}
		s.mu.Unlock()
		return Scan{Observation: sample, Err: ctx.Err()}
	}
}

func Index(rows []driver.VMListItem) map[string]driver.VMListItem {
	live := make(map[string]driver.VMListItem, len(rows))
	for _, v := range rows {
		live[driver.NewVMRef(v.DriverID, v.Name).Key()] = v
	}
	return live
}
