package vmuse

import (
	"crypto/rand"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

const DefaultCapacity = 256

var Default = NewRecorder(DefaultCapacity, os.Getenv("REIMS_GO_VMUSE_TRACE") == "1")

type Recorder struct {
	enabled  atomic.Bool
	current  atomic.Pointer[Root]
	capacity int
	init     sync.Once
	salt     string
	mu       sync.Mutex
	ring     []sample
	next     int
	count    int
}

func NewRecorder(capacity int, enabled bool) *Recorder {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	r := &Recorder{capacity: capacity}
	r.AdvanceRoot(0)
	r.SetEnabled(enabled)
	return r
}

// AdvanceRoot publishes the token captured by new requests. In-flight
// traces retain their old token even if they finish after publication.
func (r *Recorder) AdvanceRoot(gen uint64) *Root {
	root := &Root{dataRootGen: gen}
	r.current.Store(root)
	return root
}

func (r *Recorder) Enabled() bool { return r.enabled.Load() }
func (r *Recorder) SetEnabled(enabled bool) {
	if enabled {
		r.init.Do(func() {
			r.salt = rand.Text()
			r.mu.Lock()
			r.ring = make([]sample, r.capacity)
			r.mu.Unlock()
		})
	}
	r.enabled.Store(enabled)
}

func (r *Recorder) push(s sample) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.Enabled() {
		return
	}
	r.ring[r.next] = s
	r.next = (r.next + 1) % len(r.ring)
	r.count = min(r.count+1, len(r.ring))
}

// Copy fixed-size values under the lock. Sorting and map construction
// happen outside it, and callers never share maps with the ring.
func (r *Recorder) snapshot(limit int) []sample {
	r.mu.Lock()
	defer r.mu.Unlock()
	if limit <= 0 || limit > r.count {
		limit = r.count
	}
	out := make([]sample, limit)
	for i := range out {
		out[i] = r.ring[(r.next-1-i+len(r.ring))%len(r.ring)]
	}
	return out
}

// Recent returns newest first. A non-positive limit selects the whole ring.
func (r *Recorder) Recent(limit int) []TraceRecord {
	samples := r.snapshot(limit)
	out := make([]TraceRecord, len(samples))
	for i := range samples {
		s := &samples[i]
		out[i] = s.record
		out[i].StagesUS = make(map[string]int64)
		for j, n := range s.calls {
			if n > 0 {
				out[i].StagesUS[Stage(j).String()] = s.durations[j].Microseconds()
			}
		}
	}
	return out
}

type distribution struct {
	values []int64
	calls  int
}

func (d *distribution) add(us int64, n int) {
	d.values = append(d.values, us)
	d.calls += n
}

func (d *distribution) timing() pluginproto.VMUseTiming {
	n := len(d.values)
	if n == 0 {
		return pluginproto.VMUseTiming{}
	}
	slices.Sort(d.values)
	at := func(p int) int64 { return d.values[(n*p-1)/100] }
	return pluginproto.VMUseTiming{Samples: n, Calls: d.calls, P50US: at(50), P95US: at(95), P99US: at(99)}
}

type timings struct {
	total  distribution
	stages [len(sample{}.calls)]distribution
}

func (d *timings) add(s *sample) {
	d.total.add(s.record.TotalUS, 1)
	for i, n := range s.calls {
		if n > 0 {
			d.stages[i].add(s.durations[i].Microseconds(), n)
		}
	}
}

func (d *timings) summary() pluginproto.VMUseMethodSummary {
	out := pluginproto.VMUseMethodSummary{VMUseTiming: d.total.timing(), Stages: map[string]pluginproto.VMUseTiming{}}
	for i, stage := range d.stages {
		if stage.calls > 0 {
			out.Stages[Stage(i).String()] = stage.timing()
		}
	}
	return out
}

// Summary is for internal use only. A plugin must always use its scoped view.
func (r *Recorder) Summary() pluginproto.VMUseSummary {
	return summarize(r.snapshot(0))
}

func (r *Recorder) pluginSummary(root *Root, pluginID string) pluginproto.VMUseSummary {
	if pluginID == "" || root == nil || root != r.current.Load() {
		return pluginproto.VMUseSummary{}
	}
	samples := slices.DeleteFunc(r.snapshot(0), func(s sample) bool { return s.root != root || s.pluginID != pluginID })
	out := summarize(samples)
	if r.current.Load() != root {
		return pluginproto.VMUseSummary{}
	}
	return out
}

func summarize(samples []sample) pluginproto.VMUseSummary {
	var all timings
	methods := map[string]*timings{}
	out := pluginproto.VMUseSummary{Methods: map[string]pluginproto.VMUseMethodSummary{}}
	for i := range samples {
		s := &samples[i]
		if !s.record.OK {
			out.Failures++
		}
		all.add(s)
		name := s.record.Method
		if methods[name] == nil {
			methods[name] = &timings{}
		}
		methods[name].add(s)
	}
	aggregate := all.summary()
	out.Total, out.Stages = aggregate.VMUseTiming, aggregate.Stages
	for name, d := range methods {
		out.Methods[name] = d.summary()
	}
	return out
}
