package sidecarproc

import (
	"os"
	"sync"
	"testing"
)

func TestSidecarJobContainsPIDConcurrentWithClose(t *testing.T) {
	job, err := NewSidecarJob(0)
	if err != nil {
		t.Fatalf("NewSidecarJob: %v", err)
	}
	pid := uint32(os.Getpid())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = job.ContainsPID(pid)
			}
		}()
	}
	job.Close()
	wg.Wait()
	if job.ContainsPID(pid) {
		t.Fatal("closed SidecarJob must not claim ownership of any PID")
	}
}
