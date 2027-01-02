package plugin

import (
	"context"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestManagerCloseLogWorkers(t *testing.T) {
	before := runtime.NumGoroutine()
	for round := range 20 {
		m, err := NewManager(ManagerOptions{DataRoot: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		r := m.Registry()
		bus := r.Hooks()
		if err := r.Register(PluginDef{Manifest: Manifest{ID: "logger"}, Desired: true, Activate: func(_ context.Context, sc *Scope) error {
			bus.Subscribe(sc, HookRegistration{Event: EventLogOnLine, Handler: func(ctx context.Context, _ any) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}})
			return nil
		}}); err != nil {
			t.Fatal(err)
		}
		r.Reconcile(t.Context())
		var group sync.WaitGroup
		start := make(chan struct{})
		for range 4 {
			group.Go(func() {
				<-start
				for range 512 {
					bus.EmitLogLine("vm", "app", "line")
				}
			})
		}
		close(start)
		for range 32 {
			bus.EmitLogLine("vm", "app", "start")
		}
		if round%2 == 0 {
			group.Go(bus.Close)
		}
		m.Close()
		group.Wait()
		if bus.HasSubscribers(EventLogOnLine) || bus.logCh != nil || !bus.closed {
			t.Fatal("log delivery still enabled")
		}
	}
	runtime.Gosched()
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines before=%d after=%d", before, after)
	}
}

func TestLogBatcherRestartAndIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := NewHookBus(nil)
		defer bus.Close()
		slow := newScope("a.slow", nil)
		bus.Subscribe(slow, HookRegistration{Event: EventLogOnLine, Handler: func(ctx context.Context, _ any) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}})
		var got []string
		fast := HookRegistration{Event: EventLogOnLine, Handler: func(_ context.Context, raw any) (any, error) {
			lines := raw.([]LogLineEvent)
			got = append(got, lines[0].Line)
			return nil, nil
		}}
		sc := newScope("z.fast", nil)
		bus.Subscribe(sc, fast)
		for range logQueueDepth + 2 {
			for range 32 {
				bus.EmitLogLine("vm", "app", "full")
			}
			synctest.Wait()
		}
		if len(got) != logQueueDepth+2 || bus.DroppedLogLines() != 32 {
			t.Fatalf("healthy batches=%d dropped deliveries=%d", len(got), bus.DroppedLogLines())
		}
		bus.EmitLogLine("vm", "app", "stale")
		slow.Dispose()
		sc.Dispose()
		<-bus.logIdle
		if bus.logCh != nil || bus.HasSubscribers(EventLogOnLine) {
			t.Fatal("batcher not idle")
		}
		bus.Subscribe(newScope("restart", nil), fast)
		bus.EmitLogLine("vm", "app", "fresh")
		time.Sleep(151 * time.Millisecond)
		synctest.Wait()
		if len(got) != logQueueDepth+3 || got[len(got)-1] != "fresh" {
			t.Fatalf("restart delivery: %v", got)
		}
	})
}

func TestLogBurstOrdered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := NewHookBus(nil)
		defer bus.Close()
		var got []LogLineEvent
		bus.Subscribe(newScope("burst", nil), HookRegistration{Event: EventLogOnLine, Handler: func(_ context.Context, raw any) (any, error) {
			got = append(got, raw.([]LogLineEvent)...)
			return nil, nil
		}})
		for i := range 256 {
			bus.EmitLogLine("vm", "app", strconv.Itoa(i))
		}
		synctest.Wait()
		if len(got) != 256 || bus.DroppedLogLines() != 0 {
			t.Fatalf("got %d dropped %d", len(got), bus.DroppedLogLines())
		}
		for i, line := range got {
			if line.Line != strconv.Itoa(i) {
				t.Fatalf("at %d got %q", i, line.Line)
			}
		}
	})
}

func TestCloseJoinsLogHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := NewHookBus(nil)
		started, finished := make(chan struct{}), make(chan struct{})
		bus.Subscribe(newScope("cooperative", nil), HookRegistration{Event: EventLogOnLine, Handler: func(ctx context.Context, _ any) (any, error) {
			close(started)
			<-ctx.Done()
			time.Sleep(25 * time.Millisecond)
			close(finished)
			return nil, nil
		}})
		bus.EmitLogLine("vm", "app", "line")
		<-started
		bus.Close()
		select {
		case <-finished:
		default:
			t.Fatal("Close returned before cleanup")
		}
	})
}

func TestLogCallLimitSurvivesResubscriptionAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		defer close(unblock)
		started := make(chan struct{}, 100)
		for range 8 {
			bus := NewHookBus(nil)
			for range 6 {
				sc := newScope("stubborn", nil)
				bus.Subscribe(sc, HookRegistration{Event: EventLogOnLine, Handler: func(context.Context, any) (any, error) {
					started <- struct{}{}
					<-unblock
					return nil, nil
				}})
				for range logBatchSize {
					bus.EmitLogLine("vm", "app", "line")
				}
				synctest.Wait()
				sc.Dispose()
				synctest.Wait()
			}
			start := time.Now()
			bus.Close()
			if time.Since(start) > logShutdownTimeout {
				t.Fatal("shutdown exceeded deadline")
			}
		}
		if len(started) != maxPluginLogCalls {
			t.Fatalf("outstanding calls=%d", len(started))
		}
	})
}

func TestLogCallbackCanCloseBus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := NewHookBus(nil)
		bus.Subscribe(newScope("self", nil), HookRegistration{Event: EventLogOnLine, Handler: func(context.Context, any) (any, error) {
			bus.Close()
			return nil, nil
		}})
		bus.EmitLogLine("vm", "app", "line")
		select {
		case <-bus.logIdle:
		case <-time.After(time.Second):
			t.Fatal("reentrant shutdown stuck")
		}
	})
}
