// Package vmuse owns opt-in, process-local VM Use diagnostics.
package vmuse

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/control/vmtrace"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

type Span = vmtrace.Span
type Stage = vmtrace.Stage

const (
	ControlDispatch     = vmtrace.ControlDispatch
	SidecarRPC          = vmtrace.SidecarRPC
	HostAuth            = vmtrace.HostAuth
	HostResolveVM       = vmtrace.HostResolveVM
	HostSnapshot        = vmtrace.HostSnapshot
	HostBrokerAudit     = vmtrace.HostBrokerAudit
	ConsoleLockWait     = vmtrace.ConsoleLockWait
	ConsoleFileLockWait = vmtrace.ConsoleFileLockWait
	ConsoleQMPDial      = vmtrace.ConsoleQMPDial
	ConsoleQMPExec      = vmtrace.ConsoleQMPExec
	ThumbSize           = vmtrace.ThumbSize
	ThumbDecodeScale    = vmtrace.ThumbDecodeScale
	ThumbEncode         = vmtrace.ThumbEncode
	HostBase64          = vmtrace.HostBase64
	HostTotal           = vmtrace.HostTotal
)

// TraceRecord is the entire export allowlist. No caller-supplied identifiers,
// attributes, error strings, request bodies or response bodies are retained.
type TraceRecord struct {
	TraceID      string           `json:"trace_id"`
	Method       string           `json:"method"`
	VMHash       string           `json:"vm_hash"`
	OK           bool             `json:"ok"`
	ErrorCode    string           `json:"error_code"`
	TotalUS      int64            `json:"total_us"`
	StagesUS     map[string]int64 `json:"stages_us"`
	SourceWidth  int              `json:"source_width"`
	SourceHeight int              `json:"source_height"`
	OutputWidth  int              `json:"output_width"`
	OutputHeight int              `json:"output_height"`
	PayloadBytes int              `json:"payload_bytes"`
}

// Root is an immutable identity for one data directory generation.
// Distinct hosts and repeated visits to a directory never share a token.
type Root struct {
	dataRootGen uint64
	Metadata    Cache
}

func (r *Root) Matches(gen uint64) bool { return r != nil && r.dataRootGen == gen }

type sample struct {
	root       *Root
	pluginID   string
	recordedAt time.Time
	record     TraceRecord
	durations  [vmtrace.StageCount]time.Duration
	calls      [vmtrace.StageCount]int
}

type Trace struct {
	mu       sync.Mutex
	recorder *Recorder
	start    time.Time
	sample   sample
	unscoped bool
	failure  string
}

func WithTrace(ctx context.Context, t *Trace) context.Context {
	if t == nil {
		return ctx
	}
	return vmtrace.WithTrace(ctx, t)
}

func TraceFromContext(ctx context.Context) *Trace {
	t, _ := vmtrace.TraceFromContext(ctx).(*Trace)
	return t
}

func StartSpan(ctx context.Context, stage Stage) Span { return vmtrace.StartSpan(ctx, stage) }

// Open independent roots on each side of a process boundary. Never guess
// which concurrent channel call caused a plugin's reverse request.
func init() {
	vmtrace.Register(func(method string) vmtrace.Observer {
		if t := Default.Start(method); t != nil {
			return t
		}
		return nil
	})
}

// BeginHost joins an inbound RPC, or starts a trace for direct host calls.
func BeginHost(ctx context.Context, method string) (context.Context, vmtrace.Request) {
	return vmtrace.Begin(ctx, method, HostTotal)
}

func (r *Recorder) Start(method string) *Trace {
	if !r.Enabled() {
		return nil
	}
	if method != "control.dispatch" {
		if !strings.HasPrefix(method, "host/vm.") && !strings.HasPrefix(method, "host/console.") && !strings.HasPrefix(method, "host/session.") {
			return nil
		}
		if _, ok := pluginproto.Lookup(method); !ok {
			return nil
		}
	}
	t := &Trace{recorder: r, start: time.Now()}
	t.sample.root = r.current.Load()
	t.sample.record.Method = strings.Clone(method)
	t.sample.record.TraceID = rand.Text()
	return t
}

func (t *Trace) Observe(stage Stage, elapsed time.Duration) {
	if stage >= vmtrace.StageCount {
		return
	}
	t.mu.Lock()
	t.sample.durations[stage] += elapsed
	t.sample.calls[stage]++
	t.mu.Unlock()
}

// BindCaller accepts only identity from the registered handler, never a
// channel target, request parameter or another caller's inherited context.
func (t *Trace) BindCaller(root *Root, pluginID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unscoped || t.sample.record.Method == "control.dispatch" {
		return
	}
	// Fail closed if an inherited context crosses a caller or generation boundary.
	if pluginID == "" || root == nil || t.sample.root != root || (t.sample.pluginID != "" && t.sample.pluginID != pluginID) {
		t.sample.pluginID = ""
		t.unscoped = true
		return
	}
	t.sample.pluginID = pluginID
}

// BindVM hashes the canonical reference with a process-local random salt.
// A list spanning multiple VMs has no single identity.
func (t *Trace) BindVM(ref string) {
	if t == nil || ref == "" {
		return
	}
	digest := sha256.Sum256([]byte(t.recorder.salt + ref))
	t.mu.Lock()
	t.sample.record.VMHash = hex.EncodeToString(digest[:16])
	t.mu.Unlock()
}

func (t *Trace) imageSize(sw, sh, w, h, n int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	r := &t.sample.record
	r.SourceWidth, r.SourceHeight, r.OutputWidth, r.OutputHeight, r.PayloadBytes = sw, sh, w, h, n
	t.mu.Unlock()
}

// The enclosing transport may have delivered a valid partial result.
func (t *Trace) BatchFailed(code string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failure = code
}

func (t *Trace) Finish(err error) {
	if t == nil {
		return
	}
	now := time.Now()
	code := errorCode(err)
	t.mu.Lock()
	defer t.mu.Unlock()
	r := &t.sample.record
	if !t.sample.recordedAt.IsZero() {
		return
	}
	t.sample.recordedAt = now.UTC()
	r.TotalUS = now.Sub(t.start).Microseconds()
	r.OK, r.ErrorCode = err == nil, code
	if t.failure != "" && err == nil {
		r.OK = false
		r.ErrorCode = t.failure
	}
	t.recorder.push(t.sample)
}

func errorCode(err error) string {
	switch {
	case err == vmtrace.ErrPanic:
		return "panic"
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	prefix, _, _ := strings.Cut(err.Error(), ":")
	switch prefix {
	case "not_authorized", "vm_not_running", "timeout", "secret_missing", "user_takeover", "session_paused",
		"confirmation_denied", "confirmation_required", "computer_use_unavailable", "permission_denied", "not_ready", "host_shutting_down":
		return strings.Clone(prefix)
	}
	return "error"
}

// Background preserves only timing for lookups which historically run
// independently of request cancellation.
func Background(ctx context.Context) context.Context {
	return WithTrace(context.Background(), TraceFromContext(ctx))
}

// HostAudit keeps a successfully transported prefix distinct from a
// successful operation. Only bounded, host-defined categories reach logs.
func HostAudit(ctx context.Context, method string, result any, err error) (string, string, error) {
	if err != nil {
		if method == "host/console.batch" {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			method += " " + BatchFailure(err, "")
		}
		return "HOST_API_ERROR", method, err
	}
	if out, ok := result.(pluginproto.ConsoleBatchResult); ok && out.Error != "" {
		TraceFromContext(ctx).BatchFailed(out.Error)
		return "HOST_API_ERROR", method + " " + out.Error, nil
	}
	return "HOST_API", method, nil
}
