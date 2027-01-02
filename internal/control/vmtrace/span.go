// Package vmtrace lets transports and the console report timings without
// importing application services. Only the host installs a recorder.
package vmtrace

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

type Stage uint8

const (
	ControlDispatch Stage = iota
	SidecarRPC
	HostAuth
	HostResolveVM
	HostSnapshot
	HostBrokerAudit
	ConsoleLockWait
	ConsoleFileLockWait
	ConsoleQMPDial
	ConsoleQMPExec
	ThumbSize
	ThumbDecodeScale
	ThumbEncode
	HostBase64
	HostTotal
	StageCount
)

var names = [StageCount]string{
	ControlDispatch: "control.dispatch", SidecarRPC: "sidecar.rpc",
	HostAuth: "host.auth", HostResolveVM: "host.resolve_vm", HostSnapshot: "host.snapshot",
	HostBrokerAudit: "host.broker_audit", ConsoleLockWait: "console.lock_wait",
	ConsoleFileLockWait: "console.filelock_wait", ConsoleQMPDial: "console.qmp_dial",
	ConsoleQMPExec: "console.qmp_exec", ThumbSize: "thumb.size", ThumbDecodeScale: "thumb.decode_scale",
	ThumbEncode: "thumb.encode", HostBase64: "host.base64", HostTotal: "host.total",
}

func (s Stage) String() string {
	if s >= StageCount {
		return ""
	}
	return names[s]
}

type Observer interface {
	Observe(Stage, time.Duration)
	Finish(error)
}

type key struct{}

func WithTrace(ctx context.Context, t Observer) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, key{}, t)
}

func TraceFromContext(ctx context.Context) Observer {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(key{}).(Observer)
	return t
}

type Span struct {
	observer Observer
	stage    Stage
	start    time.Time
}

func StartSpan(ctx context.Context, stage Stage) Span {
	if t := TraceFromContext(ctx); t != nil && stage < StageCount {
		return Span{t, stage, time.Now()}
	}
	return Span{}
}

func (s Span) End() {
	if s.observer != nil {
		s.observer.Observe(s.stage, time.Since(s.start))
	}
}

// A transport owns only the trace it opened. Nested calls add spans to
// their caller and never publish an incomplete record.
type Factory func(method string) Observer

var factory atomic.Pointer[Factory]

func Register(f Factory) { factory.Store(&f) }

type Request struct {
	span  Span
	owner Observer
}

func Begin(ctx context.Context, method string, stage Stage) (context.Context, Request) {
	var owner Observer
	if f := factory.Load(); f != nil && TraceFromContext(ctx) == nil {
		owner = (*f)(method)
		ctx = WithTrace(ctx, owner)
	}
	return ctx, Request{StartSpan(ctx, stage), owner}
}

func (r Request) End(err error) {
	r.span.End()
	if r.owner != nil {
		r.owner.Finish(err)
	}
}

// ErrPanic is a constant marker. Never recover or inspect the panic value.
var ErrPanic = errors.New("panic")

// EndOnReturn also closes the span during stack unwinding. Only the
// outermost request publishes the final status.
func (r Request) EndOnReturn(completed *bool, err *error) {
	if !*completed {
		r.End(ErrPanic)
		return
	}
	r.End(*err)
}
