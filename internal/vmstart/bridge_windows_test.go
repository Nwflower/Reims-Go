package vmstart

import (
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// A launcher closing its job must not strand a detached QEMU without networking.
func TestBridgeWorkerJobPolicy(t *testing.T) {
	for _, policy := range []uint32{windows.CREATE_NEW_PROCESS_GROUP, windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB} {
		qemu := &syscall.SysProcAttr{CreationFlags: policy | windows.CREATE_SUSPENDED}
		worker := bridgeCommand("reims-go.exe", qemu).SysProcAttr
		if !worker.HideWindow || worker.CreationFlags != policy|windows.CREATE_NO_WINDOW {
			t.Fatalf("unexpected worker attributes for policy %#x: %+v", policy, worker)
		}
	}
}
