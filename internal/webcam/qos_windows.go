//go:build windows

package webcam

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modWinMM    = syscall.NewLazyDLL("winmm.dll")

	procGetCurrentProcess     = modKernel32.NewProc("GetCurrentProcess")
	procGetCurrentThread      = modKernel32.NewProc("GetCurrentThread")
	procGetThreadPriority     = modKernel32.NewProc("GetThreadPriority")
	procSetThreadPriority     = modKernel32.NewProc("SetThreadPriority")
	procSetProcessInformation = modKernel32.NewProc("SetProcessInformation")
	procRtlMoveMemory         = modKernel32.NewProc("RtlMoveMemory")
	procGlobalLock            = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock          = modKernel32.NewProc("GlobalUnlock")
	procTimeBeginPeriod       = modWinMM.NewProc("timeBeginPeriod")
	procTimeEndPeriod         = modWinMM.NewProc("timeEndPeriod")
)

const (
	processPowerThrottlingClass       = 4
	processPowerThrottlingCurrentVer  = 1
	processPowerThrottlingExecSpeed   = 0x1
	processPowerThrottlingIgnoreTimer = 0x4
	threadPriorityAboveNormal         = 1
	threadPriorityErrorReturn         = 0x7FFFFFFF
)

type processPowerThrottlingState struct {
	Version     uint32
	ControlMask uint32
	StateMask   uint32
}

var (
	qosDisableOnce sync.Once
	timerResMu     sync.Mutex
	timerResRefs   int
)

// disableProcessPowerThrottling turns off Windows 11 EcoQoS execution-speed
// throttling and background timer coalescing for the process once.
func disableProcessPowerThrottling() {
	qosDisableOnce.Do(func() {
		hProc, _, _ := procGetCurrentProcess.Call()
		state := processPowerThrottlingState{
			Version:     processPowerThrottlingCurrentVer,
			ControlMask: processPowerThrottlingExecSpeed | processPowerThrottlingIgnoreTimer,
			StateMask:   0,
		}
		_, _, _ = procSetProcessInformation.Call(
			hProc,
			processPowerThrottlingClass,
			uintptr(unsafe.Pointer(&state)),
			unsafe.Sizeof(state),
		)
	})
}

// promoteCameraThread pins the current goroutine to an OS thread and raises
// only that thread's priority to THREAD_PRIORITY_ABOVE_NORMAL. The returned
// cleanup restores the prior priority and unlocks the OS thread.
func promoteCameraThread() func() {
	runtime.LockOSThread()
	hThread, _, _ := procGetCurrentThread.Call()
	prev, _, _ := procGetThreadPriority.Call(hThread)
	_, _, _ = procSetThreadPriority.Call(hThread, threadPriorityAboveNormal)
	return func() {
		if uint32(prev) != threadPriorityErrorReturn {
			_, _, _ = procSetThreadPriority.Call(hThread, prev)
		}
		runtime.UnlockOSThread()
	}
}

func beginHighResTimer() {
	timerResMu.Lock()
	defer timerResMu.Unlock()
	if timerResRefs == 0 {
		_, _, _ = procTimeBeginPeriod.Call(1)
	}
	timerResRefs++
}

func endHighResTimer() {
	timerResMu.Lock()
	defer timerResMu.Unlock()
	if timerResRefs <= 0 {
		return
	}
	timerResRefs--
	if timerResRefs == 0 {
		_, _, _ = procTimeEndPeriod.Call(1)
	}
}
