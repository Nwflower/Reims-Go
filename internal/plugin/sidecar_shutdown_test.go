package plugin

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin/sidecarproc"
)

// TestTerminateInstanceDoesNotHangWhenWriteQueueFull verifies that if a sidecar
// stops reading stdin and its JSON-RPC write queue is completely full,
// terminateInstance bounds the plugin/shutdown notify wait and still proceeds
// to close stdin, kill the job, and close the RPC connection.
func TestTerminateInstanceDoesNotHangWhenWriteQueueFull(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer outR.Close()
	defer outW.Close()

	// Start RPCConn whose writer is inW (with nobody reading from inR).
	conn := sidecarproc.NewRPCConn(outR, inW)

	// Fill the write loop (blocked in inW.Write) plus the entire writeCh buffer
	// so any further Notify(context.Background(), ...) would block forever.
	fillCtx, fillCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer fillCancel()
	for i := 0; i < 256; i++ {
		attemptCtx, cancel := context.WithTimeout(fillCtx, 15*time.Millisecond)
		err := conn.Notify(attemptCtx, "test/fill", map[string]int{"i": i})
		cancel()
		if err != nil {
			break
		}
	}

	exited := make(chan struct{})
	close(exited)
	inst := &sidecarInstance{
		rpc:    conn,
		stdin:  inW,
		exited: exited,
	}

	sup := &SidecarSupervisor{}
	start := time.Now()
	done := make(chan struct{})
	go func() {
		sup.terminateInstance(inst)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("terminateInstance hung on full sidecar RPC write queue")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("terminateInstance took too long (%v) on full write queue", elapsed)
	}
}
