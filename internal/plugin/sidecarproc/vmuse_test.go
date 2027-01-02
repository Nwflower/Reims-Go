package sidecarproc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

func TestVMUseReverseRPC(t *testing.T) {
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)
	c := &RPCConn{life: t.Context(), handlers: map[string]RPCRequestHandler{}}
	c.Handle("host/vm.get", func(ctx context.Context, _ json.RawMessage) (any, error) {
		ctx, request := vmuse.BeginHost(ctx, "host/vm.get")
		defer request.End(context.DeadlineExceeded)
		vmuse.StartSpan(ctx, vmuse.HostResolveVM).End()
		return nil, context.DeadlineExceeded
	})
	before := vmuse.Default.Summary().Total.Samples
	c.dispatch(c.life, rpcEnvelope{Method: "host/vm.get"})
	records := vmuse.Default.Recent(1)
	if len(records) != 1 || records[0].ErrorCode != "timeout" || vmuse.Default.Summary().Total.Samples != before+1 {
		t.Fatal(records)
	}
	for _, stage := range []string{"sidecar.rpc", "host.total", "host.resolve_vm"} {
		if _, ok := records[0].StagesUS[stage]; !ok {
			t.Fatalf("missing %s: %+v", stage, records)
		}
	}
}

func TestVMUseReversePanic(t *testing.T) {
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)
	c := &RPCConn{life: t.Context(), handlers: map[string]RPCRequestHandler{}}
	const secret = "private RPC payload"
	c.Handle("host/vm.get", func(context.Context, json.RawMessage) (any, error) { panic(secret) })
	defer func() {
		if recover() != secret {
			t.Fatal("panic did not propagate")
		}
		recent := vmuse.Default.Recent(1)
		if len(recent) != 1 || recent[0].OK || recent[0].ErrorCode != "panic" || recent[0].Method != "host/vm.get" {
			t.Fatal(recent)
		}
		if _, ok := recent[0].StagesUS["sidecar.rpc"]; !ok {
			t.Fatal("missing RPC span")
		}
	}()
	c.dispatch(c.life, rpcEnvelope{Method: "host/vm.get"})
}

type failingRPCResult struct{ panicOnMarshal bool }

const privateMarshalDetail = "private RPC response detail"

func (r failingRPCResult) MarshalJSON() ([]byte, error) {
	if r.panicOnMarshal {
		panic(privateMarshalDetail)
	}
	return nil, errors.New(privateMarshalDetail)
}

func TestVMUseReverseResponseFailure(t *testing.T) {
	prev := vmuse.Default.Enabled()
	vmuse.Default.SetEnabled(true)
	defer vmuse.Default.SetEnabled(prev)
	for _, tc := range []struct {
		name   string
		result any
		sealed bool
		code   string
	}{
		{"marshal panic", failingRPCResult{panicOnMarshal: true}, false, "panic"},
		{"marshal error", failingRPCResult{}, false, "error"},
		{"enqueue error", nil, true, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &RPCConn{
				life:        t.Context(),
				handlers:    map[string]RPCRequestHandler{},
				writeSlots:  make(chan struct{}, 1),
				writeCh:     make(chan []byte, 1),
				writeSealed: make(chan struct{}),
			}
			if tc.sealed {
				close(c.writeSealed)
			}
			c.Handle("host/vm.get", func(context.Context, json.RawMessage) (any, error) {
				return tc.result, nil
			})
			before := vmuse.Default.Summary().Total.Samples
			func() {
				if tc.code == "panic" {
					defer func() {
						if recover() != privateMarshalDetail {
							t.Fatal("marshal panic did not propagate")
						}
					}()
				}
				c.dispatch(c.life, rpcEnvelope{ID: json.RawMessage("1"), Method: "host/vm.get"})
			}()
			recent := vmuse.Default.Recent(1)
			if vmuse.Default.Summary().Total.Samples != before+1 || len(recent) != 1 || recent[0].OK || recent[0].ErrorCode != tc.code {
				t.Fatal(recent)
			}
			if b, err := json.Marshal(recent); err != nil || bytes.Contains(b, []byte(privateMarshalDetail)) {
				t.Fatal("invalid or sensitive trace output")
			}
			if !tc.sealed && tc.code == "error" && len(c.writeCh) != 1 {
				t.Fatal("missing best-effort reply after marshal error")
			}
		})
	}
}
