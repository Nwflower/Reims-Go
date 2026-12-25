//go:build linux

package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func startSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func TestProcessCreateTimeStableForLiveProcess(t *testing.T) {
	cmd := startSleep(t)
	pid := uint32(cmd.Process.Pid)
	first, ok := ProcessCreateTime(pid)
	if !ok || first == 0 {
		t.Fatalf("ProcessCreateTime(%d) = %d, %v", pid, first, ok)
	}
	second, ok := ProcessCreateTime(pid)
	if !ok || second != first {
		t.Fatalf("create time changed: %d then %d", first, second)
	}
	if _, ok := ProcessCreateTime(0); ok {
		t.Fatal("pid 0 should not have a create time")
	}
}

func TestWaitProcessExitReturnsWhenTheProcessEnds(t *testing.T) {
	cmd := startSleep(t)
	pid := uint32(cmd.Process.Pid)
	done := make(chan error, 1)
	go func() { done <- WaitProcessExit(context.Background(), pid, "sleep") }()

	time.Sleep(200 * time.Millisecond)
	killedAt := time.Now()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitProcessExit = %v", err)
		}
		if d := time.Since(killedAt); d > time.Second {
			t.Fatalf("noticed the exit after %v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitProcessExit did not return after the process was killed")
	}
}

func TestWaitProcessExitStopsWithContext(t *testing.T) {
	cmd := startSleep(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := WaitProcessExit(ctx, uint32(cmd.Process.Pid), "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
}

func TestWaitProcessExitChecksTheImage(t *testing.T) {
	cmd := startSleep(t)
	err := WaitProcessExit(context.Background(), uint32(cmd.Process.Pid), "qemu-system-x86_64.exe")
	if !errors.Is(err, ErrOtherProcess) {
		t.Fatalf("err = %v, want ErrOtherProcess", err)
	}
}

func TestWaitProcessExitAcceptsWindowsStyleQEMUSuffix(t *testing.T) {
	if !imagePathMatches("/usr/bin/qemu-system-x86_64", "qemu-system-x86_64.exe") {
		t.Fatal("expected .exe suffix to match the Linux QEMU binary")
	}
}

func TestWaitProcessExitOnAGoneProcess(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := WaitProcessExit(ctx, uint32(cmd.Process.Pid), "sleep"); err != nil && !errors.Is(err, ErrOtherProcess) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseProcStartTime(t *testing.T) {
	stat := "1234 (sleep helper) S 1 1234 1234 0 -1 4194304 0 0 0 0 0 0 0 0 20 0 1 0 987654 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	got, ok := parseProcStartTime(stat)
	if !ok || got != 987654 {
		t.Fatalf("parseProcStartTime = %d, %v", got, ok)
	}
	self, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := parseProcStartTime(string(self)); !ok {
		t.Fatal("failed to parse /proc/self/stat")
	}
}
