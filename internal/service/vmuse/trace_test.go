package vmuse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/control/vmtrace"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func TestTraceExportAllowlist(t *testing.T) {
	r := NewRecorder(8, true)
	secrets := []string{"C:/private/owner/key.pem", "typed-phrase", "private-token-42", "--credential=abc", "SECRET_ENV=hidden", "clipboard-content", "iVBORw0KGgoAAAANSUhEUgAAAAE"}
	raw := strings.Join(secrets, " ")
	root := r.AdvanceRoot(11)
	if r.Start("host/console."+raw) != nil || r.Start("host/vm.get "+raw) != nil {
		t.Fatal("accepted an arbitrary method")
	}
	for _, err := range []error{errors.New(raw), errors.New("not_authorized: " + raw), fmt.Errorf("%s: %w", raw, context.DeadlineExceeded)} {
		tr := r.Start("host/console.typeSecret")
		ctx := WithTrace(t.Context(), tr)
		if TraceFromContext(ctx) != tr {
			t.Fatal("trace lost")
		}
		tr.BindCaller(root, raw)
		tr.BindVM(raw)
		tr.imageSize(10, 10, 5, 5, 99)
		tr.Observe(Stage(255), time.Second)
		StartSpan(ctx, HostAuth).End()
		tr.Finish(err)
		tr.Finish(nil)
	}
	records := r.Recent(0)
	if len(records) != 3 || records[0].ErrorCode != "timeout" || records[1].ErrorCode != "not_authorized" || records[2].ErrorCode != "error" {
		t.Fatalf("unsafe errors: %+v", records)
	}
	a, b := records[0], records[1]
	if a.TraceID == "" || a.TraceID == b.TraceID || a.VMHash == "" || a.VMHash != b.VMHash || a.OK || len(a.StagesUS) != 1 {
		t.Fatal("unexpected identifiers or stages")
	}
	blob, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(blob, &decoded); err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields("trace_id method vm_hash ok error_code total_us stages_us source_width source_height output_width output_height payload_bytes")
	slices.Sort(fields)
	if !slices.Equal(slices.Sorted(maps.Keys(decoded[0])), fields) {
		t.Fatalf("unexpected export fields: %v", slices.Sorted(maps.Keys(decoded[0])))
	}
	diag, err := json.Marshal(r.Diagnostics(root, raw, "1", "2", 3, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range append(secrets, a.TraceID, a.VMHash) {
		if strings.Contains(string(diag), secret) {
			t.Fatal("diagnostics contained private data")
		}
		if secret != a.TraceID && secret != a.VMHash && strings.Contains(string(blob), secret) {
			t.Fatal("trace contained private data")
		}
	}
}

func TestSummaryRanksAndWrap(t *testing.T) {
	r := NewRecorder(100, true)
	if got := r.Summary(); got.Total != (pluginproto.VMUseTiming{}) || len(got.Stages) != 0 || len(r.Recent(1)) != 0 {
		t.Fatal(got)
	}
	add := func(n int64) {
		s := sample{record: TraceRecord{Method: "host/vm.get", TotalUS: n, OK: n%2 == 0}}
		s.durations[HostResolveVM] = time.Duration(n) * time.Microsecond
		s.calls[HostResolveVM] = 2
		r.push(s)
	}
	add(9999)
	if got := r.Summary().Total; got.Samples != 1 || got.P50US != 9999 || got.P95US != 9999 || got.P99US != 9999 {
		t.Fatal(got)
	}
	for n := int64(100); n >= 1; n-- {
		add(n)
	}
	got := r.Summary()
	want := pluginproto.VMUseTiming{Samples: 100, Calls: 100, P50US: 50, P95US: 95, P99US: 99}
	if got.Total != want || got.Methods["host/vm.get"].VMUseTiming != want || got.Failures != 50 {
		t.Fatal(got)
	}
	want.Calls = 200
	if got.Stages["host.resolve_vm"] != want {
		t.Fatal(got)
	}
	recent := r.Recent(2)
	if len(recent) != 2 || recent[0].TotalUS != 1 || recent[1].TotalUS != 2 || len(r.Recent(999)) != 100 {
		t.Fatal(recent)
	}
	recent[0].StagesUS["host.resolve_vm"] = 77
	if r.Recent(1)[0].StagesUS["host.resolve_vm"] != 1 {
		t.Fatal("export mutated the ring")
	}
}

func TestRecorderConcurrent(t *testing.T) {
	r := NewRecorder(16, true)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 64 {
				tr := r.Start("host/vm.get")
				tr.Observe(HostResolveVM, 600*time.Nanosecond)
				tr.Observe(HostResolveVM, 600*time.Nanosecond)
				tr.Finish(nil)
				for _, record := range r.Recent(3) {
					if record.StagesUS["host.resolve_vm"] != 1 {
						t.Error("partial sample or rounding before accumulation")
					}
				}
				if got := r.Summary(); got.Total.Samples > 16 || got.Stages["host.resolve_vm"].Calls != 2*got.Total.Samples {
					t.Error(got)
				}
			}
		})
	}
	wg.Wait()
	if r.Summary().Total.Samples != 16 {
		t.Fatal("ring did not fill")
	}
}

func traceRequest(r *Recorder) {
	tr := r.Start("host/console.screenshot")
	ctx := WithTrace(context.Background(), tr)
	tr.BindVM("driver:vm")
	for stage := HostAuth; stage <= HostTotal; stage++ {
		StartSpan(ctx, stage).End()
	}
	tr.Finish(nil)
}

func TestTracingDisabled(t *testing.T) {
	r := NewRecorder(0, false)
	if n := testing.AllocsPerRun(500, func() { traceRequest(r) }); n != 0 {
		t.Fatalf("disabled allocated %v times", n)
	}
	if len(r.Recent(0)) != 0 {
		t.Fatal("disabled recorder kept a request")
	}
	r.SetEnabled(true)
	traceRequest(r)
	r.SetEnabled(false)
	traceRequest(r)
	if len(r.Recent(0)) != 1 {
		t.Fatal("toggle did not stop recording")
	}
}

func BenchmarkTrace(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("enabled=%t", enabled), func(b *testing.B) {
			r := NewRecorder(DefaultCapacity, enabled)
			b.ReportAllocs()
			for b.Loop() {
				traceRequest(r)
			}
		})
	}
}

func TestScopedLateFinishAndUnknownCaller(t *testing.T) {
	r := NewRecorder(8, true)
	root := r.AdvanceRoot(3)
	late := r.Start("host/vm.get")
	late.BindCaller(root, "A")
	next := r.AdvanceRoot(4)
	late.Finish(nil)
	r.Start("host/vm.get").Finish(nil)
	control := r.Start("control.dispatch")
	control.BindCaller(next, "A")
	control.Finish(nil)
	mixed := r.Start("host/vm.get")
	mixed.BindCaller(next, "A")
	mixed.BindCaller(next, "B")
	mixed.BindCaller(next, "A")
	mixed.Finish(nil)
	if got := r.pluginSummary(next, "A"); got.Total.Samples != 0 {
		t.Fatal(got)
	}
	if r.pluginSummary(root, "A").Total.Samples != 0 || r.pluginSummary(next, "").Total.Samples != 0 || r.pluginSummary(next, "B").Total.Samples != 0 || r.Summary().Total.Samples != 4 {
		t.Fatal("scope bypass or missing internal samples")
	}
	if s := r.snapshot(0)[3]; s.pluginID != "A" || s.root.dataRootGen != 3 || s.recordedAt.IsZero() {
		t.Fatal("lost original scope or completion time")
	}
}

func wrappedRequest(ctx context.Context, root *Root) {
	ctx, outer := vmtrace.Begin(ctx, "host/vm.get", vmtrace.SidecarRPC)
	var err error
	completed := false
	defer outer.EndOnReturn(&completed, &err)
	ctx, host := BeginHost(ctx, "host/vm.get")
	defer host.EndOnReturn(&completed, &err)
	TraceFromContext(ctx).BindCaller(root, "test")
	StartSpan(ctx, HostAuth).End()
	StartSpan(ctx, HostResolveVM).End()
	StartSpan(ctx, HostBrokerAudit).End()
	completed = true
}

func TestDisabledWrapperAllocations(t *testing.T) {
	prev := Default.Enabled()
	Default.SetEnabled(false)
	defer Default.SetEnabled(prev)
	ctx := t.Context()
	if n := testing.AllocsPerRun(1000, func() { wrappedRequest(ctx, nil) }); n != 0 {
		t.Fatalf("disabled transport allocated %v times", n)
	}
}

func BenchmarkWrappedRequest(b *testing.B) {
	prev := Default.Enabled()
	defer Default.SetEnabled(prev)
	root := Default.AdvanceRoot(1)
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("enabled=%t", enabled), func(b *testing.B) {
			Default.SetEnabled(enabled)
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				wrappedRequest(ctx, root)
			}
		})
	}
}
