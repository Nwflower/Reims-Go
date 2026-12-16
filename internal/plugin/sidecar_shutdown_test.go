package plugin

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin/sidecarproc"
)

const sidecarStallHelperEnv = "REIMS_TEST_SIDECAR_STALL_HELPER"

// TestSidecarShutdownHelperProcess acts as a real child process that never
// reads from stdin and stays alive until killed by the parent's Job Object /
// process group.
func TestSidecarShutdownHelperProcess(t *testing.T) {
	if os.Getenv(sidecarStallHelperEnv) != "1" {
		return
	}
	time.Sleep(60 * time.Second)
	os.Exit(0)
}

// TestTerminateInstanceKillsLiveStalledSubprocessWithBlockedStdin proves that
// when a real sidecar subprocess stops reading stdin and saturates both the OS
// stdin pipe buffer (blocking writeLoop in kernel WriteFile on Windows) and
// RPCConn's write queue, terminateInstance does not block on stdin.Close(),
// fires the 800ms Job Object termination deadline, and reaps the child promptly.
func TestTerminateInstanceKillsLiveStalledSubprocessWithBlockedStdin(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestSidecarShutdownHelperProcess$")
	cmd.Env = append(os.Environ(), sidecarStallHelperEnv+"=1")
	sidecarproc.ConfigureSidecarCmd(cmd)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatal(err)
	}
	job, err := sidecarproc.NewSidecarJob(0)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		t.Fatal(err)
	}
	defer job.Close()

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		t.Fatal(err)
	}
	if err := job.Assign(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("assign helper pid %d to job: %v", cmd.Process.Pid, err)
	}

	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	conn := sidecarproc.NewRPCConn(stdout, stdin)
	defer conn.Close()

	// Saturate both the OS stdin pipe buffer and RPCConn.writeCh so writeLoop
	// is genuinely blocked in WriteFile(stdin) before terminateInstance runs.
	chunk := strings.Repeat("x", 16*1024)
	saturated := false
	for i := 0; i < 256; i++ {
		attemptCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		nerr := conn.Notify(attemptCtx, "test/fill", map[string]any{"i": i, "pad": chunk})
		cancel()
		if nerr != nil {
			saturated = true
			break
		}
	}
	if !saturated {
		t.Fatal("failed to saturate sidecar stdin pipe and RPC write queue")
	}

	inst := &sidecarInstance{
		cmd:    cmd,
		job:    job,
		rpc:    conn,
		stdin:  stdin,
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
	case <-time.After(4 * time.Second):
		t.Fatal("terminateInstance hung on live stalled subprocess with blocked stdin pipe")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("terminateInstance took too long (%v) on live stalled subprocess", elapsed)
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("stalled sidecar subprocess did not exit after Job Object termination")
	}
}
