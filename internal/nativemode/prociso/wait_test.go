package prociso_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/service/vm"
)

func TestWaitProcessExitChild(t *testing.T) {
	if os.Getenv("REIMS_WAIT_CHILD") != "1" {
		return
	}
	fmt.Print("R")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func TestWaitProcessExit(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("creation time requires Windows or Linux procfs")
	}
	const wakeLimit = 500 * time.Millisecond
	cmd := exec.Command(os.Args[0], "-test.run=^TestWaitProcessExitChild$")
	cmd.Env = append(os.Environ(), "REIMS_WAIT_CHILD=1", "GORACE=atexit_sleep_ms=0")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = in.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	if _, err = io.ReadFull(out, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	pid := uint32(cmd.Process.Pid)
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok {
		t.Fatal("missing creation time")
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	start := time.Now()
	if err := prociso.WaitProcessExit(ctx, pid, uint64(ct)+1); err != nil || time.Since(start) >= wakeLimit {
		t.Fatalf("reused PID: %v after %v", err, time.Since(start))
	}
	t.Logf("identity mismatch %.3f ms", float64(time.Since(start))/float64(time.Millisecond))
	wait := func(ctx context.Context) <-chan error {
		result := make(chan error, 1)
		go func() { result <- prociso.WaitProcessExit(ctx, pid, uint64(ct)) }()
		select {
		case err := <-result:
			t.Fatalf("returned while running: %v", err)
		case <-time.After(30 * time.Millisecond):
		}
		return result
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	result := wait(cancelCtx)
	start = time.Now()
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) || time.Since(start) >= wakeLimit {
		t.Fatalf("cancel: %v after %v", err, time.Since(start))
	}
	t.Logf("cancel wake %.3f ms", float64(time.Since(start))/float64(time.Millisecond))
	result = wait(ctx)
	start = time.Now()
	_ = in.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(start)
	t.Logf("stdin EOF to process exit notification %.3f ms", float64(elapsed)/float64(time.Millisecond))
	if elapsed >= wakeLimit {
		t.Errorf("slow exit notification: %v", elapsed)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := prociso.WaitProcessExit(ctx, pid, uint64(ct)); err != nil {
		t.Fatal(err)
	}
}

func TestAgentACKRace(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("handoff proof requires process creation time")
	}
	pid := uint32(os.Getpid())
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok {
		t.Fatal("missing creation time")
	}
	for _, tc := range []struct {
		name   string
		ready  bool
		result error
		commit bool
	}{
		{"exited", true, nil, false},
		{"denied", true, syscall.EACCES, false},
		{"already-canceled", true, context.Canceled, false},
		{"exit-during-cancel", false, nil, false},
		{"denied-during-cancel", false, syscall.EACCES, false},
		{"live", false, context.Canceled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for i := range 50 {
				ack, exited := make(chan error, 1), make(chan error, 1)
				ack <- nil
				waitCtx, cancel := context.WithCancel(t.Context())
				if tc.ready {
					exited <- tc.result
				} else {
					go func() {
						<-waitCtx.Done()
						exited <- tc.result
					}()
				}
				var aborted, committed bool
				err := new(handoff.LaunchGate).ExecuteHandoff(t.Context(), handoff.GateDeps{
					DataRoot: root, Store: journal.NewStore(root), WailsPID: pid, WailsCreateTime100ns: ct,
					ListAllVMs:               func(context.Context) ([]driver.VMListItem, error) { return nil, nil },
					CheckIndependentSurvival: func(context.Context) error { return nil },
					LaunchAgentAndWaitOverlay: func(ctx context.Context, _ string) error {
						return vm.WaitForAgentACK(ctx, ack, exited, cancel, time.Second)
					},
					AbortLaunchedAgent: func(context.Context) error { aborted = true; return nil },
					CommitWailsQuit:    func() error { committed = true; return nil },
				})
				cancel()
				if committed != tc.commit || aborted == tc.commit || (err == nil) != tc.commit || (!tc.commit && !errors.Is(err, handoff.ErrAgentLaunchUnconfirmed)) {
					t.Fatalf("iteration %d: commit=%t abort=%t err=%v", i, committed, aborted, err)
				}
			}
		})
	}
}
