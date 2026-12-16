package app

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestTmpStartWindowsVM(t *testing.T) {
	root := "/home/huangjinkun/.local/share/reims-go-linux"
	app := &App{cfg: &config.Config{DataRoot: root}}
	vmDir := filepath.Join(root, "data", "reims-ctl", "vms", "win11")
	if err := app.startWindowsVM(vmDir); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(vmDir, "qemu.pid"))
	if err != nil {
		t.Fatalf("no pidfile: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("find process: %v", err)
	}
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("process %d not alive: %v", pid, err)
	}
	t.Logf("started pid=%d", pid)
	_ = proc.Kill()
	_, _ = proc.Wait()
	time.Sleep(200 * time.Millisecond)
}
