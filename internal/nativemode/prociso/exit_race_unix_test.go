//go:build linux || darwin

package prociso

import (
	"os/exec"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

// A process that exits while its identity is being read must count as exited,
// never as an unreadable live process.
func TestIdentityReadsTolerateConcurrentExit(t *testing.T) {
	for i := 0; i < 100; i++ {
		cmd := exec.Command("sleep", "0.01")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := uint32(cmd.Process.Pid)
		ct, ok := journal.ProcessCreateTime100ns(pid)
		if !ok {
			_ = cmd.Wait()
			continue
		}
		reaped := make(chan struct{})
		go func() { _ = cmd.Wait(); close(reaped) }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			alive, err := journal.ProcessAliveCheck(pid, ct)
			if err != nil {
				t.Fatalf("iteration %d: %v", i, err)
			}
			if !alive {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("process did not exit")
			}
		}
		if err := WaitProcessExit(t.Context(), pid, uint64(ct)); err != nil {
			t.Fatalf("iteration %d: %v", i, err)
		}
		<-reaped
	}
}
