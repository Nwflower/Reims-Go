package vm

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"golang.org/x/sys/windows"
)

type processDriver struct{ *fakeFullDriver }

func (d processDriver) Show(context.Context, string) (driver.VMInfo, error) {
	return d.vms[0], nil
}

func TestVMEngineChild(t *testing.T) {
	if os.Getenv("REIMS_TEST_ENGINE_CHILD") == "1" {
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}

func startTestEngine(t *testing.T, image string) (int, func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), image)
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, data, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestVMEngineChild$")
	host.HideConsole(cmd)
	cmd.Env = append(os.Environ(), "REIMS_TEST_ENGINE_CHILD=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if cmd.ProcessState == nil {
			_ = input.Close()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	return cmd.Process.Pid, stop
}

func TestFyRunProcessScanStatsAndExit(t *testing.T) {
	pid, stop := startTestEngine(t, FyRunImage)
	created, ok := host.ProcessCreateTime(uint32(pid))
	if !ok {
		t.Fatal("cannot read child creation time")
	}
	info := driver.VMInfo{DriverID: driver.BuiltinReimsMacOSDriverID, Name: "test", State: "stopped", Directory: t.TempDir()}
	drv := processDriver{&fakeFullDriver{id: info.DriverID, vms: []driver.VMInfo{info}}}
	key := InventoryKey{Service: newLifecycleForHandoffTest(t, drv)}
	writeState := func(at int64) {
		t.Helper()
		raw := fmt.Sprintf(`{"pid":%d,"created_at":%d,"headless":true,"log_path":"outside.log"}`, pid, at)
		if err := os.WriteFile(filepath.Join(info.Directory, "fyrun.state.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeState(created)
	var scanner Scanner
	scan := scanner.List(t.Context(), Observation{Key: key})
	if scan.Err != nil || len(scan.Rows) != 1 || scan.Rows[0].RunningPID() != pid || !scan.Rows[0].Headless {
		t.Fatalf("managed VM scan: %+v, %v", scan.Rows, scan.Err)
	}
	row := scan.Rows[0]
	detail, err := (&Detail{source: key}).Load(t.Context(), info.DriverID, info.Name)
	if err != nil || processID(detail.Info.PID) != pid || detail.Info.State != "running" ||
		detail.ProcessLog != filepath.Join(info.Directory, "logs", "fyrun.log") ||
		detail.SerialLog != filepath.Join(info.Directory, "logs", "fyrun-serial.log") {
		t.Fatalf("stats detail: %+v, %v", detail, err)
	}
	for _, stale := range []int64{0, created + 1} {
		writeState(stale)
		if got, image := resolveProcess(row); got.RunningPID() != 0 || image == FyRunImage {
			t.Fatalf("reused PID accepted: %+v", got)
		}
	}
	writeState(created)
	exited := make(chan struct{}, 1)
	watched := map[int]bool{}
	WatchExits(t.Context(), scan.Rows, watched, func() { exited <- struct{}{} })
	if !watched[pid] {
		t.Fatal("missing FyRun waiter")
	}
	select {
	case <-exited:
		t.Fatal("premature exit notification")
	case <-time.After(100 * time.Millisecond):
	}
	stop()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("FyRun exit was missed")
	}
	if rows, err := Recheck(t.Context(), key); err != nil || len(rows) != 1 || rows[0].State != "stopped" {
		t.Fatalf("stale record revived exited VM: %+v, %v", rows, err)
	}
	qpid, _ := startTestEngine(t, QEMUImage)
	if err := os.WriteFile(filepath.Join(info.Directory, "qemu.pid"), fmt.Append(nil, qpid), 0600); err != nil {
		t.Fatal(err)
	}
	if got, image := resolveProcess(driver.VMListItem{Dir: info.Directory, State: "stopped"}); got.RunningPID() != qpid || image != QEMUImage {
		t.Fatalf("stale FyRun record hid QEMU: %+v, %s", got, image)
	}
}

func TestDiskUsageRetriesAfterSharingViolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.qcow2")
	data := make([]byte, 1024)
	copy(data, "QFI\xfb")
	binary.BigEndian.PutUint32(data[4:], 3)
	binary.BigEndian.PutUint64(data[24:], 128<<30)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	detail := Detail{Info: driver.VMInfo{DiskPath: path}, disk: &diskCache{}}
	func() {
		h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		if f, err := os.Open(path); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			if f != nil {
				f.Close()
			}
			t.Fatalf("expected sharing violation, got %v", err)
		}
		if du := detail.Usage(); du.Format != "raw" || detail.disk.info != nil {
			t.Fatalf("cached unreadable header: %+v", du)
		}
	}()
	if du := detail.Usage(); du.Format != "qcow2" || du.VirtualBytes != 128<<30 {
		t.Fatalf("did not retry unchanged disk after unlock: %+v", du)
	}
}
