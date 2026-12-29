package vmmdriver

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func BenchmarkControlReadLoopParse(b *testing.B) {
	line := []byte("  " + `{"id":17,"ok":true,"result":{"state":"running","window_gen":123,"frame_count":128}}` + "  ")
	for _, legacy := range []bool{true, false} {
		name := "bytes"
		if legacy {
			name = "text"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var env rpcEnvelope
				var src []byte
				if legacy {
					src = []byte(strings.TrimSpace(string(line)))
				} else {
					src = bytes.TrimSpace(line)
				}
				if err := json.Unmarshal(src, &env); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkEventRingPush(b *testing.B) {
	var bus controlEventBus
	ev := ControlEvent{Event: "state"}
	for range maxControlEventRing {
		bus.record(ev)
	}
	b.ReportAllocs()
	for b.Loop() {
		bus.record(ev)
	}
}

func TestEventRingWrapOrder(t *testing.T) {
	var bus controlEventBus
	const total = 3*maxControlEventRing + 11
	for i := range total {
		bus.record(ControlEvent{Event: "state", FrameCount: uint64(i)})
	}
	bus.close()
	ch, _, _, unsub := bus.subscribeWithSnapshot()
	defer unsub()
	for i := total - maxControlEventRing; i < total; i++ {
		if ev, ok := <-ch; !ok || ev.FrameCount != uint64(i) {
			t.Fatalf("want %d got %+v", i, ev)
		}
	}
	if _, ok := <-ch; ok {
		t.Fatal("extra event")
	}
}

func TestControlResponseSurvivesScannerReuse(t *testing.T) {
	stream := `  {"id":1,"result":{"value":"original"}}  ` + "\n" + strings.Repeat(`{"id":2,"result":{"value":"overwritten"}}`+"\n", 4096)
	reply := make(chan rpcResponse, 1)
	c := ControlClient{proc: &execProcess{stdout: io.NopCloser(strings.NewReader(stream))}, readyCh: make(chan ReadyEvent, 1), closedCh: make(chan struct{}), pending: map[uint64]chan rpcResponse{1: reply}}
	c.readStdout()
	if resp := <-reply; resp.err != nil || string(resp.result) != `{"value":"original"}` {
		t.Fatalf("corrupt response: %s, %v", resp.result, resp.err)
	}
}
